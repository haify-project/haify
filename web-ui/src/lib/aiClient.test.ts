import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ApprovalGoneError,
  addAIKBDoc,
  aiBase,
  decideApproval,
  getAIConfig,
  getAIHealth,
  getAIKBList,
  resolveAIKBSpellings,
  runAIKBDoctor,
  saveAIConfig,
  streamChat,
  type AIEvent,
} from './aiClient';

class MemoryStorage {
  private map = new Map<string, string>();
  getItem(k: string): string | null {
    return this.map.get(k) ?? null;
  }
  setItem(k: string, v: string): void {
    this.map.set(k, v);
  }
  removeItem(k: string): void {
    this.map.delete(k);
  }
  clear(): void {
    this.map.clear();
  }
}

function streamResponse(chunks: string[], headers: Record<string, string> = {}): Response {
  const enc = new TextEncoder();
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const c of chunks) controller.enqueue(enc.encode(c));
      controller.close();
    },
  });
  return new Response(body, { status: 200, headers });
}

describe('aiClient', () => {
  const storage = new MemoryStorage();

  beforeEach(() => {
    storage.clear();
    vi.stubGlobal('localStorage', storage);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('resolves aiBase from localStorage override or same-origin default', () => {
    expect(aiBase()).toBe('');
    storage.setItem('haify.ai_base', 'https://copilot.local:7634/');
    expect(aiBase()).toBe('https://copilot.local:7634');
  });

  it('streams NDJSON frames across chunk boundaries and normalizes payloads', async () => {
    storage.setItem('haify_api_token', 'tok-abc');
    const fetchMock = vi.fn().mockResolvedValue(
      streamResponse(
        [
          '{"t":"tool","name":"haify_ha_list","args":{"all":true}}\n{"t":"tool_',
          'result","name":"haify_ha_list"}\nnot-json\n',
          '{"t":"text","d":"hello "}\n{"t":"reset"}\n{"t":"text","d":"final"}\n',
          '{"t":"suggestion","action":"ha.evict","params":{"resource":"r1"},"reason":"node lost","severity":"high","verdict":{"blocked":false}}\n',
          '{"t":"approval","id":"ap-1","server":"haify","name":"haify_pool_trim","args":{"pool":"vg0"}}\n',
          '{"t":"outcome","status":"blocked","d":"waiting"}\n{"t":"done"}',
        ],
        { 'X-Session-Id': 'sess-42' },
      ),
    );
    vi.stubGlobal('fetch', fetchMock);

    const events: AIEvent[] = [];
    const res = await streamChat('check ha', 'sess-old', (e) => events.push(e), undefined, 'HA');

    expect(res.sessionId).toBe('sess-42');
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0];
    expect(url).toBe('/ai/chat/stream');
    expect((init.headers as Record<string, string>).Authorization).toBe('Bearer tok-abc');
    expect(JSON.parse(init.body as string)).toEqual({
      message: 'check ha',
      session_id: 'sess-old',
      page: 'HA',
    });

    expect(events.map((e) => e.type)).toEqual([
      'tool',
      'tool_result',
      'text',
      'reset',
      'text',
      'suggestion',
      'approval',
      'outcome',
      'done',
    ]);
    expect(events[5]).toEqual({
      type: 'suggestion',
      suggestion: {
        action: 'ha.evict',
        params: { resource: 'r1' },
        reason: 'node lost',
        severity: 'high',
        verdict: { blocked: false },
      },
    });
    expect(events[6]).toEqual({
      type: 'approval',
      approval: {
        id: 'ap-1',
        server: 'haify',
        name: 'haify_pool_trim',
        args: { pool: 'vg0' },
      },
    });
  });

  it('throws on non-OK stream response and handles approval 404 as ApprovalGoneError', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('backend down', { status: 502 })));
    await expect(streamChat('hi', undefined, () => {})).rejects.toThrow('AI backend 502: backend down');

    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('', { status: 404 })));
    await expect(decideApproval('ap-gone', true)).rejects.toBeInstanceOf(ApprovalGoneError);

    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(null, { status: 204 })));
    await expect(decideApproval('ap-ok', false, 'no')).resolves.toBeUndefined();
  });

  it('calls config, health, and knowledge base endpoints with auth headers', async () => {
    storage.setItem('haify_api_token', 'secret');
    const fetchMock = vi.fn((url: string) => {
      if (url === '/ai/config') {
        return Promise.resolve(
          new Response(
            JSON.stringify({
              llmBaseUrl: 'https://api.example',
              llmModel: 'm1',
              hasApiKey: true,
              embModel: 'emb',
              embDim: 768,
              editable: true,
            }),
          ),
        );
      }
      if (url === '/ai/health') {
        return Promise.resolve(
          new Response(JSON.stringify({ ok: true, mcp: [{ Name: 'haify', Connected: true, Tools: 50, Skipped: 10 }] })),
        );
      }
      if (url === '/ai/kb/list') {
        return Promise.resolve(
          new Response(JSON.stringify({ ok: true, sources: [], chunks: 12, graph_nodes: 34, graph_edges: 56, dim: 768 })),
        );
      }
      if (url === '/ai/kb/doctor') {
        return Promise.resolve(
          new Response(JSON.stringify({ ok: true, checks: [{ name: 'embedder', status: 'pass' }] })),
        );
      }
      if (url.startsWith('/ai/kb/resolve')) {
        return Promise.resolve(
          new Response(JSON.stringify({ applied: url.includes('apply=true'), merged: 2, groups: [] })),
        );
      }
      if (url === '/ai/kb/doc') {
        return Promise.resolve(new Response(JSON.stringify({ ok: true, id: 'note-1' })));
      }
      return Promise.resolve(new Response('not found', { status: 404 }));
    });
    vi.stubGlobal('fetch', fetchMock);

    expect((await getAIConfig()).llmModel).toBe('m1');
    expect((await saveAIConfig({ llmModel: 'm2' })).llmModel).toBe('m1');
    expect((await getAIHealth()).mcp[0].Tools).toBe(50);
    expect((await getAIKBList()).graph_nodes).toBe(34);
    expect((await runAIKBDoctor()).checks[0].status).toBe('pass');
    expect((await resolveAIKBSpellings(false)).applied).toBe(false);
    expect((await resolveAIKBSpellings(true)).applied).toBe(true);
    expect((await addAIKBDoc({ id: 'note-1', title: 'T', content: 'C' })).id).toBe('note-1');
  });
});
