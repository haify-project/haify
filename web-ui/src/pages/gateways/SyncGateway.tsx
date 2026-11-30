import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, Resource } from '@/services/api';
import { toast } from 'sonner';
import { Copy, Loader2, Plus } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Skeleton } from '@/components/ui/skeleton';
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { ResourceSelect } from './CreateGatewayDialog';
import { Mono } from './GatewayDetailPanels';
import { QueryError, EmptyRow, RemoveButton } from './ManageControls';
import { type GatewayDetail } from './useGatewayDetail';

// ---------- Sync gateway ----------
//
// A directory haify-sync clients on macOS, Windows and Linux keep a full
// local copy of (pkg/dirsync). Clients are tokens on the gateway's state
// volume: listed and changed only while it runs.

export function CreateSyncForm({
  resources,
  onCreated,
}: {
  resources: Resource[];
  onCreated: () => void;
}) {
  const [resource, setResource] = useState('');
  const [serviceIp, setServiceIp] = useState('');
  const [port, setPort] = useState('');

  const mutation = useMutation({
    mutationFn: () =>
      api.createSyncGateway({ resource, serviceIp, port: port ? Number(port) : undefined }),
    onSuccess: () => {
      toast.success('Sync gateway created');
      onCreated();
    },
    onError: (e: Error) => toast.error(e.message),
  });

  return (
    <form
      className="space-y-4 pt-2"
      onSubmit={(e) => {
        e.preventDefault();
        mutation.mutate();
      }}
    >
      <ResourceSelect resources={resources} value={resource} onChange={setResource} />
      <div className="grid grid-cols-3 gap-3">
        <div className="col-span-2 space-y-1.5">
          <Label>Service IP (CIDR)</Label>
          <Input
            className="font-mono"
            value={serviceIp}
            onChange={(e) => setServiceIp(e.target.value)}
            placeholder="192.168.1.220/24"
            required
          />
        </div>
        <div className="space-y-1.5">
          <Label>Port</Label>
          <Input
            className="font-mono"
            inputMode="numeric"
            value={port}
            onChange={(e) => setPort(e.target.value.replace(/\D/g, ''))}
            placeholder="3378"
          />
        </div>
      </div>
      <Button type="submit" disabled={mutation.isPending || !resource || !serviceIp}>
        {mutation.isPending && <Loader2 className="mr-2 h-4 w-4 animate-spin" />}
        Create sync gateway
      </Button>
    </form>
  );
}

function joinCommand(url: string, fingerprint: string, token: string) {
  return `haify-sync join <dir> --server ${url} --fingerprint ${fingerprint} --token ${token}\nhaify-sync install <dir>`;
}

export function ManageSync({ resource }: { resource: string }) {
  const queryClient = useQueryClient();
  const queryKey = ['sync-clients', resource];
  const { data, isLoading, error } = useQuery({
    queryKey,
    queryFn: () => api.listSyncClients(resource),
    retry: false,
  });
  const [name, setName] = useState('');
  const [joined, setJoined] = useState<{ name: string; command: string } | null>(null);
  const invalidate = () => queryClient.invalidateQueries({ queryKey });

  const add = useMutation({
    mutationFn: () => api.addSyncClient(resource, name),
    onSuccess: (r) => {
      setJoined({ name, command: joinCommand(r.url, r.fingerprint, r.token) });
      setName('');
      invalidate();
    },
    onError: (e: Error) => toast.error(e.message),
  });
  const remove = useMutation({
    mutationFn: (client: string) => api.removeSyncClient(resource, client),
    onSuccess: () => {
      toast.success('Client removed');
      invalidate();
    },
    onError: (e: Error) => toast.error(e.message),
  });

  const clients = data?.clients ?? [];
  return (
    <div className="space-y-4">
      {data?.url ? (
        <dl className="space-y-1 text-[12.5px]">
          <div className="flex gap-3">
            <dt className="w-24 shrink-0 text-muted-foreground">URL</dt>
            <dd>
              <Mono value={data.url} />
            </dd>
          </div>
          <div className="flex gap-3">
            <dt className="w-24 shrink-0 text-muted-foreground">Certificate</dt>
            <dd className="min-w-0 truncate">
              <Mono value={data.fingerprint ?? ''} />
            </dd>
          </div>
        </dl>
      ) : null}

      {joined ? (
        <div className="space-y-2 rounded-lg border border-border bg-muted/60 p-3">
          <div className="flex items-center justify-between gap-2">
            <p className="text-sm font-medium">{joined.name}</p>
            <Button
              size="sm"
              variant="outline"
              onClick={() => {
                void navigator.clipboard.writeText(joined.command);
                toast.success('Copied');
              }}
            >
              <Copy className="h-3 w-3" />
              Copy
            </Button>
          </div>
          <pre className="overflow-x-auto font-mono text-[11.5px] whitespace-pre-wrap break-all">
            {joined.command}
          </pre>
          <p className="text-xs text-muted-foreground">Shown once.</p>
        </div>
      ) : null}

      <p className="text-sm font-medium">Clients</p>
      {error ? (
        <QueryError message={(error as Error).message} />
      ) : isLoading ? (
        <Skeleton className="h-24 w-full" />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Machine</TableHead>
              <TableHead className="text-right">Action</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {clients.length === 0 ? (
              <EmptyRow colSpan={2} label="No clients" />
            ) : (
              clients.map((c) => (
                <TableRow key={c}>
                  <TableCell>
                    <Mono value={c} className="text-xs" />
                  </TableCell>
                  <TableCell className="text-right">
                    <RemoveButton
                      title="Remove client?"
                      description={`Revoke "${c}"? Its local copy stays on that machine and is no longer synced.`}
                      onConfirm={() => remove.mutate(c)}
                    />
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      )}

      <form
        className="flex items-end gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          add.mutate();
        }}
      >
        <div className="flex-1 space-y-1.5">
          <Label>Machine name</Label>
          <Input
            className="font-mono"
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="macbook"
          />
        </div>
        <Button type="submit" disabled={add.isPending || !name}>
          {add.isPending ? <Loader2 className="h-4 w-4 animate-spin" /> : <Plus />}
          Add
        </Button>
      </form>
    </div>
  );
}

/** The expanded row: the gateway's address and its clients. */
export function SyncDetailPanel({
  detail,
  onManage,
}: {
  detail: GatewayDetail;
  onManage: () => void;
}) {
  const q = detail.syncClients;
  if (q.isLoading) return <Skeleton className="h-24 w-full" />;
  if (q.error || !q.data) {
    return <QueryError message={q.error ? (q.error as Error).message : 'Unavailable'} />;
  }
  const clients = q.data.clients ?? [];
  return (
    <div className="space-y-3">
      <div className="eyebrow">Clients</div>
      {clients.length === 0 ? (
        <p className="text-[12.5px] text-muted-foreground">None</p>
      ) : (
        <div className="flex flex-wrap gap-1.5">
          {clients.map((c) => (
            <Mono key={c} value={c} className="rounded border border-border bg-card px-2 py-0.5 text-[11.5px]" />
          ))}
        </div>
      )}
      <Button size="sm" variant="outline" onClick={onManage}>
        <Plus />
        Add client
      </Button>
    </div>
  );
}
