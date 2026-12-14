import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { toast } from 'sonner';
import { Check, AlertTriangle, X, Loader2, Plus, Stethoscope, GitMerge } from 'lucide-react';

import {
  addAIKBDoc,
  getAIHealth,
  getAIKBList,
  resolveAIKBSpellings,
  runAIKBDoctor,
  type AIKBDoctor,
  type AIKBResolve,
} from '@/lib/aiClient';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Skeleton } from '@/components/ui/skeleton';
import { cn } from '@/lib/utils';

export function KnowledgeCard({ editable }: { editable: boolean }) {
  const queryClient = useQueryClient();
  const [doctorResult, setDoctorResult] = useState<AIKBDoctor | null>(null);
  const [resolveResult, setResolveResult] = useState<AIKBResolve | null>(null);
  const [noteOpen, setNoteOpen] = useState(false);
  const [noteId, setNoteId] = useState('');
  const [noteTitle, setNoteTitle] = useState('');
  const [noteContent, setNoteContent] = useState('');

  const health = useQuery({
    queryKey: ['ai-health'],
    queryFn: getAIHealth,
  });

  const kb = useQuery({
    queryKey: ['ai-kb-list'],
    queryFn: getAIKBList,
  });

  const doctor = useMutation({
    mutationFn: runAIKBDoctor,
    onSuccess: (res) => setDoctorResult(res),
    onError: (e: Error) => toast.error(e.message),
  });

  const resolve = useMutation({
    mutationFn: (apply: boolean) => resolveAIKBSpellings(apply),
    onSuccess: (res) => {
      setResolveResult(res);
      if (res.applied) {
        toast.success(`Merged ${res.merged}`);
        queryClient.invalidateQueries({ queryKey: ['ai-kb-list'] });
      }
    },
    onError: (e: Error) => toast.error(e.message),
  });

  const addNote = useMutation({
    mutationFn: () =>
      addAIKBDoc({
        id: noteId.trim(),
        title: noteTitle.trim() || noteId.trim(),
        content: noteContent.trim(),
      }),
    onSuccess: (res) => {
      toast.success(`Saved ${res.id}`);
      setNoteId('');
      setNoteTitle('');
      setNoteContent('');
      setNoteOpen(false);
      queryClient.invalidateQueries({ queryKey: ['ai-kb-list'] });
    },
    onError: (e: Error) => toast.error(e.message),
  });

  return (
    <Card className="max-w-2xl gap-0 py-5">
      <CardContent className="space-y-5 px-5">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-[14.5px] font-semibold">Knowledge graph &amp; MCP</h2>
          <div className="flex flex-wrap items-center gap-1.5">
            <Button
              size="sm"
              variant="outline"
              disabled={doctor.isPending}
              onClick={() => doctor.mutate()}
            >
              {doctor.isPending ? (
                <Loader2 className="mr-1.5 size-3.5 animate-spin" />
              ) : (
                <Stethoscope className="mr-1.5 size-3.5" />
              )}
              Doctor
            </Button>
            <Button
              size="sm"
              variant="outline"
              disabled={resolve.isPending}
              onClick={() => resolve.mutate(false)}
            >
              {resolve.isPending ? (
                <Loader2 className="mr-1.5 size-3.5 animate-spin" />
              ) : (
                <GitMerge className="mr-1.5 size-3.5" />
              )}
              Resolve aliases
            </Button>
            {editable && (
              <Button
                size="sm"
                variant="outline"
                onClick={() => setNoteOpen((v) => !v)}
              >
                <Plus className="mr-1.5 size-3.5" />
                Add note
              </Button>
            )}
          </div>
        </div>

        <div className="space-y-2">
          <div className="eyebrow">MCP servers</div>
          {health.isLoading ? (
            <Skeleton className="h-8 w-64" />
          ) : health.isError ? (
            <p className="text-[12.5px] text-status-bad-text">
              {(health.error as Error).message}
            </p>
          ) : (
            <div className="flex flex-wrap gap-2">
              {(health.data?.mcp ?? []).map((m) => (
                <div
                  key={m.Name}
                  className="flex items-center gap-2 rounded-lg border border-border bg-secondary/40 px-2.5 py-1.5 text-[12.5px]"
                >
                  <span
                    className={cn(
                      'size-2 rounded-full',
                      m.Connected ? 'bg-status-ok' : 'bg-status-bad',
                    )}
                  />
                  <span className="font-mono font-medium">{m.Name}</span>
                  <span className="font-mono text-muted-foreground">{m.Tools} tools</span>
                  {m.Err ? (
                    <span className="max-w-48 truncate text-status-bad-text" title={m.Err}>
                      {m.Err}
                    </span>
                  ) : null}
                </div>
              ))}
            </div>
          )}
        </div>

        <div className="border-t border-border pt-4">
          <div className="eyebrow">Index</div>
          {kb.isLoading ? (
            <Skeleton className="mt-2 h-14 w-full" />
          ) : kb.isError ? (
            <p className="mt-2 text-[12.5px] text-status-bad-text">
              {(kb.error as Error).message}
            </p>
          ) : kb.data ? (
            <div className="mt-2 grid grid-cols-2 gap-3 sm:grid-cols-5">
              <Metric label="Sources" value={kb.data.sources.length} />
              <Metric label="Chunks" value={kb.data.chunks} />
              <Metric label="Nodes" value={kb.data.graph_nodes} />
              <Metric label="Edges" value={kb.data.graph_edges} />
              <Metric label="Dim" value={kb.data.dim} />
            </div>
          ) : null}
        </div>

        {noteOpen && editable && (
          <div className="space-y-3 border-t border-border pt-4">
            <div className="eyebrow">Cluster note</div>
            <div className="grid gap-3 sm:grid-cols-2">
              <div className="grid gap-1.5">
                <Label className="text-[12.5px]">ID</Label>
                <Input
                  value={noteId}
                  onChange={(e) => setNoteId(e.target.value)}
                  placeholder="incident-2026-12"
                  className="font-mono text-[13px]"
                  spellCheck={false}
                />
              </div>
              <div className="grid gap-1.5">
                <Label className="text-[12.5px]">Title</Label>
                <Input
                  value={noteTitle}
                  onChange={(e) => setNoteTitle(e.target.value)}
                  placeholder="node2 failover note"
                  className="text-[13px]"
                />
              </div>
            </div>
            <div className="grid gap-1.5">
              <Label className="text-[12.5px]">Content</Label>
              <textarea
                rows={4}
                value={noteContent}
                onChange={(e) => setNoteContent(e.target.value)}
                className="w-full rounded-md border border-input bg-transparent px-3 py-2 text-[13px] shadow-xs outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50"
              />
            </div>
            <div className="flex gap-2">
              <Button
                size="sm"
                disabled={!noteId.trim() || !noteContent.trim() || addNote.isPending}
                onClick={() => addNote.mutate()}
              >
                {addNote.isPending ? <Loader2 className="mr-1.5 size-3.5 animate-spin" /> : null}
                Save
              </Button>
              <Button size="sm" variant="outline" onClick={() => setNoteOpen(false)}>
                Cancel
              </Button>
            </div>
          </div>
        )}

        {doctorResult && (
          <div className="space-y-2 border-t border-border pt-4">
            <div className="flex items-center justify-between">
              <div className="eyebrow">Doctor</div>
              <Badge variant="outline" className="font-mono text-[11px]">
                {doctorResult.ok ? 'ok' : 'failed'}
              </Badge>
            </div>
            <div className="space-y-1.5">
              {doctorResult.checks.map((c) => (
                <div
                  key={c.name}
                  className="flex items-start gap-2 rounded-md border border-border px-2.5 py-1.5 text-[12.5px]"
                >
                  <CheckIcon status={c.status} />
                  <div className="min-w-0 flex-1">
                    <span className="font-mono font-medium">{c.name}</span>
                    {c.detail ? (
                      <span className="ml-2 text-muted-foreground">{c.detail}</span>
                    ) : null}
                  </div>
                </div>
              ))}
            </div>
          </div>
        )}

        {resolveResult && (
          <div className="space-y-2 border-t border-border pt-4">
            <div className="flex items-center justify-between gap-2">
              <div className="eyebrow">Entity aliases</div>
              {!resolveResult.applied && resolveResult.groups.length > 0 && editable && (
                <Button
                  size="sm"
                  disabled={resolve.isPending}
                  onClick={() => resolve.mutate(true)}
                >
                  Merge {resolveResult.groups.length}
                </Button>
              )}
            </div>
            {resolveResult.groups.length === 0 ? (
              <p className="font-mono text-[12.5px] text-muted-foreground">0 duplicate groups</p>
            ) : (
              <div className="space-y-1">
                {resolveResult.groups.map((g) => (
                  <div
                    key={g.canonical}
                    className="rounded-md border border-border px-2.5 py-1.5 font-mono text-[12px]"
                  >
                    <span className="font-medium">{g.canonical}</span>
                    <span className="mx-1.5 text-muted-foreground">&larr;</span>
                    <span className="text-muted-foreground">{g.aliases.join(', ')}</span>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  );
}

function Metric({ label, value }: { label: string; value: number }) {
  return (
    <div className="rounded-lg border border-border bg-secondary/30 px-3 py-2">
      <div className="text-[11px] text-muted-foreground">{label}</div>
      <div className="mt-0.5 font-mono text-[15px] font-semibold tabular-nums">
        {value.toLocaleString()}
      </div>
    </div>
  );
}

function CheckIcon({ status }: { status: string }) {
  if (status === 'pass' || status === 'ok') {
    return <Check className="mt-0.5 size-3.5 shrink-0 text-status-ok" />;
  }
  if (status === 'warn') {
    return <AlertTriangle className="mt-0.5 size-3.5 shrink-0 text-status-warn" />;
  }
  return <X className="mt-0.5 size-3.5 shrink-0 text-status-bad-text" />;
}
