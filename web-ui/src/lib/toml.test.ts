import { describe, expect, it } from 'vitest';
import {
  buildPromoterTomlPreview,
  buildPromoterTomlPreviewOrdered,
  extractStartArrayItems,
  mountUnitFor,
  ocfAgentToStartLine,
  ocfUnitFor,
  vipUnitFor,
} from './toml';

describe('toml helpers', () => {
  it('extracts start array items with mixed quotes and multiline layout', () => {
    const raw = `
[[promoter]]
[promoter.resources.data]
runner = "systemd"
start = [
  "var-lib-data.mount",
  'service-ip@10.0.0.10-24.service',
  "ocf:heartbeat:exportfs exp path=\\"/data\\"",
]
`;
    expect(extractStartArrayItems(raw)).toEqual([
      'var-lib-data.mount',
      'service-ip@10.0.0.10-24.service',
      'ocf:heartbeat:exportfs exp path="/data"',
    ]);
    expect(extractStartArrayItems('[promoter.resources.empty]\nrunner = "systemd"\n')).toBeNull();
  });

  it('formats OCF start lines and quotes values with whitespace or commas', () => {
    expect(
      ocfAgentToStartLine({
        provider: 'heartbeat',
        name: 'exportfs',
        instance: 'exp0',
        params: { directory: '/srv/nfs', options: 'rw,no_root_squash', empty: '' },
      }),
    ).toBe("ocf:heartbeat:exportfs exp0 directory=/srv/nfs options='rw,no_root_squash'");
  });

  it('builds mount, VIP, and escaped OCF systemd unit names', () => {
    expect(mountUnitFor('/var/lib/redisha')).toBe('var-lib-redisha.mount');
    expect(vipUnitFor('192.168.1.50/24')).toBe('service-ip@192.168.1.50-24.service');
    expect(vipUnitFor('192.168.1.50')).toBe('service-ip@192.168.1.50-32.service');
    expect(vipUnitFor('   ')).toBe('');
    expect(ocfUnitFor('fs-data', 'res0')).toBe('ocf.rs@fs\\x2ddata_res0.service');
  });

  it('renders promoter TOML previews matching backend layout', () => {
    expect(buildPromoterTomlPreviewOrdered('', [])).toBe('# select a resource to preview');

    const ordered = buildPromoterTomlPreviewOrdered('pg', [
      { kind: 'unit', unit: 'var-lib-pg.mount' },
      {
        kind: 'ocf',
        agent: {
          provider: 'heartbeat',
          name: 'IPaddr2',
          instance: 'vip',
          params: { cidr_netmask: '24', ip: '10.0.0.50' },
        },
      },
    ]);
    expect(ordered).toContain('[promoter.resources.pg]');
    expect(ordered).toContain('  "var-lib-pg.mount",\n  "ocf:heartbeat:IPaddr2 vip cidr_netmask=24 ip=10.0.0.50"');

    const legacy = buildPromoterTomlPreview({
      resource: 'redis',
      vip: '10.0.0.60/24',
      mountPoint: '/var/lib/redis',
      services: ['redis-server.service'],
      ocfAgents: [],
    });
    expect(legacy).toContain('"var-lib-redis.mount",\n"service-ip@10.0.0.60-24.service",\n  "redis-server.service"');
  });
});
