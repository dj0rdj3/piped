import { api } from '../../src/lib/api.ts';
import type {
  APIClient,
  HostInput,
  JobInput,
  NotificationInput,
} from '../../src/lib/api-contracts.d.ts';

// These cases are compiled, never executed or bundled. Each expected compiler
// error is an assertion: loosening the client makes TypeScript reject this file.
export async function verifyContracts(
  host: HostInput,
  job: JobInput,
  notification: NotificationInput,
  destination: '/hosts' | '/jobs',
  method: 'POST' | 'DELETE',
) {
  const declared: APIClient = api;
  const client: typeof api = declared;
  const hosts = await client('/hosts?limit=50');
  hosts.hosts[0].name satisfies string;
  // @ts-expect-error Lists do not contain a write response.
  void hosts.host.name;
  const saved = await client('/hosts', { method: 'POST', body: host });
  saved.host.id satisfies string;
  // @ts-expect-error A write response is not a list.
  void saved.hosts;
  await client('/hosts/id', { method: 'PUT', body: host });
  await client('/hosts/id', { method: 'DELETE', body: { version: 7 } });
  await client('/jobs', { method: 'POST', body: job });
  await client('/notifications/id', { method: 'PUT', body: notification });
  // @ts-expect-error A destination union cannot send a host body to a job.
  await client(destination, { method: 'POST', body: host });
  // @ts-expect-error Callers must narrow a method that could delete a collection.
  await client('/hosts', { method, body: host });
  const output = await client('/runs/run/hosts/host/output?before=42&offset=17');
  output.chunks[0].data satisfies string;
  // @ts-expect-error Output is not a run detail.
  void output.run;
  const detail = await client('/runs/run');
  void detail.run.hosts;
  // @ts-expect-error Run detail is not output.
  void detail.chunks;
  const configuration = await client('/plugins/demo/configurations', {
    method: 'POST',
    body: { name: 'Home' },
  });
  configuration.manifest.id satisfies string;
  // @ts-expect-error A created configuration is not a list.
  void configuration.configurations;
  const configurations = await client('/plugins/demo/configurations');
  configurations.configurations[0].sha256 satisfies string;
  const keys = await client('/api-keys');
  keys.keys[0].name satisfies string;
  // @ts-expect-error Readable keys never contain a token.
  void keys.token;
  const issued = await client('/api-keys', {
    method: 'POST',
    body: {
      name: 'automation',
      scopes: ['hosts:read'],
      expires_in_hours: 24,
      current_password: 'confirmation',
    },
  });
  issued.token satisfies string;
  // @ts-expect-error A created key does not include a list.
  void issued.keys;
  await client('/plugins/demo/configurations/id', { method: 'DELETE' });
  await client('/auth/logout', { method: 'POST' });
  const accepted = await client('/update', { method: 'POST', body: { version: 'v1.0.1' } });
  accepted.accepted satisfies boolean;
  // @ts-expect-error Update admission does not return readiness.
  void accepted.current;
  // @ts-expect-error Unsupported paths have no response fallback.
  await client('/missing');
  // @ts-expect-error Unknown query paths must not be treated as output.
  await client('/missing?after=1');
  // @ts-expect-error Parameters occupy one path segment.
  await client('/runs/id/unrecognized');
  // @ts-expect-error A collection cannot be deleted.
  await client('/hosts', { method: 'DELETE', body: { version: 1 } });
  // @ts-expect-error Reading an account cannot change its password.
  await client('/users', { method: 'GET', body: { password: 'secret' } });
  // @ts-expect-error A host write needs the full validated input.
  await client('/hosts', { method: 'POST', body: { version: 0 } });
  // @ts-expect-error Mutation bodies cannot bypass the contract with unknown values.
  await client('/hosts', { method: 'POST', body: null as unknown });
  // @ts-expect-error Unsupported properties are not accepted on a request literal.
  await client('/hosts/id', { method: 'DELETE', body: { version: 1, password: 'secret' } });
  // @ts-expect-error Mutations requiring confirmation cannot omit the body.
  await client('/users/id', { method: 'DELETE' });
  // @ts-expect-error Revocation cannot create or return a token.
  void (
    await client('/api-keys/id', { method: 'DELETE', body: { current_password: 'confirmation' } })
  ).token;
  // @ts-expect-error Stringly typed methods do not authorize a request.
  await client('/hosts', { method: 'TRACE', body: host });
  // @ts-expect-error Output is read only.
  await client('/runs/run/hosts/host/output', { method: 'POST', body: {} });
  // @ts-expect-error Plugins do not receive a password in a connection test.
  await client('/plugins/demo/connection-test', { method: 'POST', body: { password: 'secret' } });
  // @ts-expect-error Terminal input must be text.
  await client('/runs/run/hosts/host/input', { method: 'POST', body: { data: 123 } });
}
