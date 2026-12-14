"""Tests for haifyclient.py and HaifySR.py: python3 -m unittest discover -s deploy/xcp-ng"""

import http.server
import importlib.util
import json
import os
import sys
import tempfile
import threading
import types
import unittest

_HERE = os.path.dirname(os.path.abspath(__file__))
if _HERE not in sys.path:
    sys.path.insert(0, _HERE)

import haifyclient  # noqa: E402


class FakeXenError(Exception):
    def __init__(self, code, opterr=""):
        super().__init__(f"{code}: {opterr}" if opterr else code)
        self.code = code
        self.opterr = opterr


def _load_haify_sr():
    """Import HaifySR.py with minimal stubs for XCP-ng dom0 SM modules."""
    sm_typing = types.ModuleType("sm_typing")
    sm_typing.Dict = dict
    sm_typing.List = list
    sm_typing.Optional = lambda t: t
    sm_typing.Tuple = tuple
    sm_typing.override = lambda fn: fn

    xs_errors = types.ModuleType("xs_errors")
    xs_errors.XenError = FakeXenError

    util = types.ModuleType("util")
    util.logs = []
    util.cmds = []
    util.wait_ok = True
    util.next_uuid = "new-vdi-uuid"
    util.SMlog = lambda msg: util.logs.append(msg)
    util.pread2 = lambda cmd: util.cmds.append(list(cmd)) or ""
    util.SRtoXML = lambda d: "<SRlist/>"
    util.wait_for_path = lambda path, timeout: util.wait_ok
    util.gen_uuid = lambda: util.next_uuid

    sr_mod = types.ModuleType("SR")

    class BaseSR:
        def __init__(self, srcmd, sr_uuid):
            self.dconf = dict(srcmd.dconf)
            self.uuid = sr_uuid
            self.vdis = {}
            self.session = srcmd.session
            self.scanned = False
            self.db_updated = False
            self.load(sr_uuid)

        def scan(self, sr_uuid):
            self.scanned = True

        def _db_update(self):
            self.db_updated = True

    sr_mod.SR = BaseSR
    sr_mod.registered = []
    sr_mod.registerSR = lambda cls: sr_mod.registered.append(cls)

    vdi_mod = types.ModuleType("VDI")

    class BaseVDI:
        def __init__(self, sr, uuid):
            self.sr = sr
            self.uuid = uuid
            self.size = 0
            self.utilisation = 0
            self.read_only = False
            self.introduced = False
            self.forgotten = False
            self.updated = False
            self.load(uuid)

        def attach(self, sr_uuid, vdi_uuid):
            return self.get_params()

        def get_params(self):
            return f"params:{self.uuid}:{self.size}"

        def _db_introduce(self):
            self.introduced = True

        def _db_forget(self):
            self.forgotten = True

        def _db_update(self):
            self.updated = True

    vdi_mod.VDI = BaseVDI

    srcmd_mod = types.ModuleType("SRCommand")
    srcmd_mod.run = lambda *a, **kw: None

    stubs = {
        "sm_typing": sm_typing,
        "xs_errors": xs_errors,
        "util": util,
        "SR": sr_mod,
        "VDI": vdi_mod,
        "SRCommand": srcmd_mod,
    }
    saved = {k: sys.modules.get(k) for k in stubs}
    sys.modules.update(stubs)
    try:
        spec = importlib.util.spec_from_file_location("HaifySR", os.path.join(_HERE, "HaifySR.py"))
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        return mod, util
    finally:
        for k, prev in saved.items():
            if prev is None:
                sys.modules.pop(k, None)
            else:
                sys.modules[k] = prev


haify_sr, sm_util = _load_haify_sr()


class ClientHelpersTest(unittest.TestCase):
    def test_base_url_variants(self):
        self.assertEqual(haifyclient.base_url("10.0.0.10"), "http://10.0.0.10:3375")
        self.assertEqual(haifyclient.base_url("10.0.0.10:4444"), "http://10.0.0.10:4444")
        self.assertEqual(haifyclient.base_url("https://ctrl.local/"), "https://ctrl.local")
        self.assertEqual(haifyclient.base_url("[::1]:3375"), "http://[::1]:3375")

    def test_read_token(self):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "token")
            with open(p, "w") as f:
                f.write("  secret-tok \n")
            self.assertEqual(haifyclient.read_token(p), "secret-tok")
            self.assertEqual(haifyclient.read_token(os.path.join(d, "missing")), "")


class ClientHTTPTest(unittest.TestCase):
    def setUp(self):
        self.seen = []
        self.responses = {}
        seen, responses = self.seen, self.responses

        class Handler(http.server.BaseHTTPRequestHandler):
            def _handle(self, method):
                length = int(self.headers.get("Content-Length") or 0)
                body = json.loads(self.rfile.read(length).decode()) if length else None
                seen.append((method, self.path, self.headers.get("Authorization"), body))
                status, payload = responses.get((method, self.path), (200, {"success": True}))
                raw = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            def do_GET(self): self._handle("GET")
            def do_POST(self): self._handle("POST")
            def do_PATCH(self): self._handle("PATCH")
            def do_DELETE(self): self._handle("DELETE")
            def log_message(self, *args): pass

        self.srv = http.server.HTTPServer(("127.0.0.1", 0), Handler)
        self.addCleanup(self.srv.server_close)
        t = threading.Thread(target=self.srv.serve_forever, daemon=True)
        t.start()
        self.addCleanup(self.srv.shutdown)
        port = self.srv.server_address[1]
        self.client = haifyclient.HaifyClient(f"127.0.0.1:{port}", token="tok123")

    def test_auth_and_endpoints(self):
        self.responses[("GET", "/v1/resources")] = (200, {"resources": [{"name": "r1"}]})
        self.assertEqual(self.client.resources(), [{"name": "r1"}])
        self.assertEqual(self.seen[-1][2], "Bearer tok123")

        self.client.promote("xcp-1", "h1")
        self.assertEqual(self.seen[-1][:2], ("POST", "/v1/resources/xcp-1/primary"))
        self.assertEqual(self.seen[-1][3], {"resource": "xcp-1", "node": "h1", "quorumGuarded": True})

        self.client.resize("xcp-1", 2 << 30)
        self.assertEqual(self.seen[-1][:2], ("PATCH", "/v1/resources/xcp-1/volumes/0"))
        self.assertEqual(self.seen[-1][3]["sizeBytes"], 2 << 30)

        self.client.populate("dst", "src", "s1", "h1")
        self.assertEqual(self.seen[-1][:2], ("POST", "/v1/resources/dst/populate"))
        self.assertTrue(self.seen[-1][3]["sourceSnapshot"]["replicated"])

    def test_not_found_and_errors(self):
        self.responses[("GET", "/v1/resources/missing")] = (404, {"message": "resource not found"})
        self.assertIsNone(self.client.resource("missing"))

        self.responses[("GET", "/v1/resources/boom")] = (500, {"message": "internal boom"})
        with self.assertRaises(haifyclient.HaifyError):
            self.client.resource("boom")

        self.responses[("POST", "/v1/resources")] = (200, {"success": False, "message": "quota full"})
        with self.assertRaisesRegex(haifyclient.HaifyError, "quota full"):
            self.client.create({"name": "r1"})

        self.responses[("GET", "/v1/pools")] = (200, b"not-json")
        with self.assertRaisesRegex(haifyclient.HaifyError, "unreadable"):
            self.client.pools()


class FakeClient:
    def __init__(self):
        self.calls = []
        self.pool_list = []
        self.node_list = []
        self.res_map = {}
        self.fail_on = {}

    def _rec(self, name, *args):
        self.calls.append((name,) + args)
        if name in self.fail_on:
            raise haifyclient.HaifyError(self.fail_on[name])

    def pools(self):
        self._rec("pools")
        return list(self.pool_list)

    def nodes(self):
        self._rec("nodes")
        return list(self.node_list)

    def resources(self):
        self._rec("resources")
        return list(self.res_map.values())

    def resource(self, name):
        self._rec("resource", name)
        return self.res_map.get(name)

    def create(self, payload):
        self._rec("create", payload)
        self.res_map[payload["name"]] = {
            "name": payload["name"],
            "nodes": payload.get("nodes", ["h1", "h2"]),
            "volumes": [{"sizeBytes": payload["sizeBytes"]}],
            "labels": payload.get("labels", {}),
        }

    def delete(self, name):
        self._rec("delete", name)
        self.res_map.pop(name, None)

    def attach_diskless(self, name, node):
        self._rec("attach_diskless", name, node)

    def promote(self, name, node):
        self._rec("promote", name, node)

    def demote(self, name, node):
        self._rec("demote", name, node)

    def resize(self, name, size_bytes):
        self._rec("resize", name, size_bytes)
        if name in self.res_map:
            self.res_map[name]["volumes"] = [{"sizeBytes": size_bytes}]

    def snapshot(self, name, snap):
        self._rec("snapshot", name, snap)

    def delete_snapshot(self, name, snap):
        self._rec("delete_snapshot", name, snap)

    def populate(self, name, src, snap, node):
        self._rec("populate", name, src, snap, node)


class HaifySRTest(unittest.TestCase):
    def setUp(self):
        sm_util.logs.clear()
        sm_util.cmds.clear()
        sm_util.wait_ok = True
        sm_util.next_uuid = "copy-uuid"
        self.fake = FakeClient()

    def _make_sr(self, dconf=None, sr_uuid="sr-1", node="h1"):
        vdi_api = types.SimpleNamespace(get_by_uuid=lambda u: f"OpaqueRef:{u}")
        session = types.SimpleNamespace(xenapi=types.SimpleNamespace(VDI=vdi_api))
        srcmd = types.SimpleNamespace(
            dconf=dconf if dconf is not None else {"controller": "10.0.0.1", "pool": "vg0", "replicas": "2"},
            session=session,
        )
        sr = haify_sr.HaifySR(srcmd, sr_uuid)
        sr.client = self.fake
        sr.node = node
        return sr

    def test_handles_and_load_validation(self):
        self.assertTrue(haify_sr.HaifySR.handles("haify"))
        self.assertFalse(haify_sr.HaifySR.handles("lvm"))

        with self.assertRaises(FakeXenError) as ctx:
            self._make_sr(dconf={"pool": "vg0"})
        self.assertEqual(ctx.exception.code, "ConfigParamsMissing")

        with self.assertRaises(FakeXenError) as ctx:
            self._make_sr(dconf={"controller": "10.0.0.1", "pool": "vg0", "replicas": "two"})
        self.assertEqual(ctx.exception.code, "ConfigParamsMissing")

    def test_create_attach_delete_and_scan(self):
        sr = self._make_sr()
        self.fake.pool_list = [
            {"name": "haify_vg0", "node": "h1", "capacityBytes": 200 << 30, "availableBytes": 150 << 30},
        ]
        with self.assertRaises(FakeXenError) as ctx:
            sr.create("sr-1", 0)
        self.assertEqual(ctx.exception.code, "SRUnavailable")

        self.fake.pool_list.append(
            {"name": "vg0", "node": "h2", "capacityBytes": 200 << 30, "availableBytes": 150 << 30},
        )
        sr.create("sr-1", 0)

        self.fake.node_list = [{"name": "h2"}]
        with self.assertRaises(FakeXenError):
            sr.attach("sr-1")
        self.fake.node_list.append({"name": "h1"})
        sr.attach("sr-1")
        self.assertIn(["modprobe", "drbd"], sm_util.cmds)

        self.fake.res_map = {
            "xcp-v1": {"name": "xcp-v1", "volumes": [{"sizeBytes": 10 << 30}],
                       "labels": {haify_sr.LABEL_SR: "sr-1", haify_sr.LABEL_VDI: "v1"}},
            "xcp-other": {"name": "xcp-other", "volumes": [{"sizeBytes": 5 << 30}],
                          "labels": {haify_sr.LABEL_SR: "sr-2", haify_sr.LABEL_VDI: "v2"}},
        }
        sr.scan("sr-1")
        self.assertEqual(list(sr.vdis.keys()), ["v1"])
        self.assertEqual(sr.physical_size, 200 << 30)
        self.assertEqual(sr.physical_utilisation, 50 << 30)
        self.assertEqual(sr.virtual_allocation, 10 << 30)

        with self.assertRaises(FakeXenError) as ctx:
            sr.delete("sr-1")
        self.assertEqual(ctx.exception.code, "SRNotEmpty")

        self.fake.res_map.pop("xcp-v1")
        sr.delete("sr-1")

    def test_vdi_lifecycle_attach_and_resize(self):
        sr = self._make_sr(node="h3")
        vdi = sr.vdi("v1")
        # Size rounds up to whole MiB.
        vdi.create("sr-1", "v1", (5 << 20) + 1)
        self.assertEqual(vdi.size, 6 << 20)
        self.assertTrue(vdi.introduced)
        created = self.fake.calls[-1][1]
        self.assertEqual(created["drbdOptions"]["on-no-quorum"], "suspend-io")
        self.assertEqual(created["labels"][haify_sr.LABEL_MANAGED], "xcp-ng")

        # h3 is not a replica -> attaches diskless before returning.
        vdi.attach("sr-1", "v1")
        self.assertIn(("attach_diskless", "xcp-v1", "h3"), self.fake.calls)

        # If host is already a member, attach does not call attach_diskless again.
        self.fake.res_map["xcp-v1"]["disklessClients"] = ["h3"]
        self.fake.calls.clear()
        vdi.attach("sr-1", "v1")
        self.assertNotIn(("attach_diskless", "xcp-v1", "h3"), self.fake.calls)

        # Device never appears -> VDIUnavailable.
        sm_util.wait_ok = False
        with self.assertRaises(FakeXenError) as ctx:
            vdi.attach("sr-1", "v1")
        self.assertEqual(ctx.exception.code, "VDIUnavailable")

        vdi.activate("sr-1", "v1")
        vdi.deactivate("sr-1", "v1")
        self.assertIn(("promote", "xcp-v1", "h3"), self.fake.calls)
        self.assertIn(("demote", "xcp-v1", "h3"), self.fake.calls)

        with self.assertRaises(FakeXenError) as ctx:
            vdi.resize("sr-1", "v1", 4 << 20)
        self.assertEqual(ctx.exception.code, "VDISize")

        vdi.resize("sr-1", "v1", 8 << 20)
        self.assertEqual(vdi.size, 8 << 20)
        self.assertTrue(vdi.updated)

        vdi.delete("sr-1", "v1")
        self.assertTrue(vdi.forgotten)
        self.assertNotIn("xcp-v1", self.fake.res_map)

    def test_snapshot_and_clone_cleanup_on_failure(self):
        sr = self._make_sr()
        vdi = sr.vdi("v1")
        vdi.create("sr-1", "v1", 10 << 20)
        vdi.label = "boot"
        self.fake.calls.clear()

        out = vdi.snapshot("sr-1", "v1")
        self.assertIn("copy-uuid", out)
        ops = [c[0] for c in self.fake.calls]
        self.assertIn("snapshot", ops)
        self.assertIn("populate", ops)
        self.assertIn("delete_snapshot", ops)

        # Populate failure must remove the partial copy AND drop the temporary snapshot.
        self.fake.calls.clear()
        sm_util.next_uuid = "failed-copy"
        self.fake.fail_on["populate"] = "disk full"
        with self.assertRaises(FakeXenError):
            vdi.clone("sr-1", "v1")
        ops = [c[0] for c in self.fake.calls]
        self.assertIn("delete", ops)
        self.assertIn("delete_snapshot", ops)
        self.assertNotIn("xcp-failed-copy", self.fake.res_map)


if __name__ == "__main__":
    unittest.main()
