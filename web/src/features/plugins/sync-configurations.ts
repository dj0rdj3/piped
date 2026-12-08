import type { PluginPackage, PluginResult, JSONValue } from '../../lib/contracts.d.ts';
import { api } from '../../lib/api.ts';

// Every request retains the normal action sandbox and deadline. Bound native UI
// fan-out to the runtime's four slots without making one long backend request.
export async function syncConfigurations(
  plugin: PluginPackage,
  action: string,
  input: Record<string, JSONValue>,
  signal: AbortSignal,
) {
  const { configurations } = await api(`/plugins/${plugin.manifest.id}/configurations`, { signal });
  const servers = configurations.filter((item) => item.connection_configured);
  if (!servers.length) {
    throw new Error('Configure a server connection before syncing.');
  }
  const results: PluginResult[] = [];
  let next = 0;
  let failed = false;
  await Promise.all(
    Array.from({ length: Math.min(4, servers.length) }, async () => {
      while (next < servers.length && !signal.aborted) {
        const index = next++;
        const id = servers[index].configuration_id || plugin.manifest.id;
        try {
          results[index] = await api(`/plugins/${id}/actions/${action}`, {
            method: 'POST',
            body: { input },
            signal,
          });
          if (results[index].error) {
            failed = true;
          }
        } catch (caught) {
          const error = caught as import('../../lib/contracts.d.ts').ErrorDetails;
          if (error.status === 401 || signal.aborted) {
            throw error;
          }
          failed = true;
        }
      }
    }),
  );
  const selected = plugin.configuration_id || plugin.manifest.id;
  const index = servers.findIndex(
    (item) => (item.configuration_id || plugin.manifest.id) === selected,
  );
  const result = results[index] || { data: {} };
  if (failed) {
    return {
      ...result,
      error: 'Sync failed for one or more servers; check their last-sync status.',
    };
  }
  return result;
}
