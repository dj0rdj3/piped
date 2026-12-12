export const user = { id: 1, username: 'fixture', created_at: 1700000000 };
export const credential = {
  id: 'credential-one',
  name: 'Fixture key',
  version: 2,
  algorithm: 'ed25519',
  public_key: 'ssh-ed25519 PUBLIC fixture',
  fingerprint: 'SHA256:fixture',
  has_passphrase: true,
};
export const host = {
  id: 'host-one',
  name: 'Fixture host',
  version: 2,
  address: '127.0.0.1',
  port: 22,
  username: 'fixture',
  tags: ['test'],
  credential_id: credential.id,
};
export const job = {
  id: 'job-one',
  name: 'Fixture job',
  version: 2,
  script: 'printf fixture',
  host_ids: [host.id],
  target_tags: [],
  excluded_host_ids: [],
  secret_names: ['TOKEN'],
  execution_mode: 'sequential',
  schedule: { enabled: false, cron: '0 2 * * *' },
};
export const target = {
  id: 'target-one',
  name: 'Fixture webhook',
  version: 2,
  type: 'webhook',
  enabled: true,
  default_enabled: true,
  method: 'POST',
  content_type: 'application/json',
  body: '{"text":"$status"}',
  endpoint: { url: 'https://example.invalid/webhook', headers: {} },
  secret_names: ['TOKEN'],
};
export const key = {
  id: 'key-one',
  name: 'Fixture key',
  prefix: 'piped_fixture',
  scopes: ['jobs:read'],
  created_at: 1700000000,
  expires_at: 1800000000,
};
export const resources = {
  users: [user, { ...user, id: 2, username: 'second' }],
  credentials: [credential],
  hosts: [host],
  jobs: [job],
  targets: [target],
  keys: [key],
  scopes: ['jobs:read'],
  tags: ['test'],
};

// Read fixtures follow API.md. Writes must be specified explicitly by each test.
// Reject unknown requests so a wrong URL/method cannot look like a successful API.
function fixtureError(message) {
  return Object.assign(new Error(message), { code: 'PIPED_TEST_FIXTURE' });
}

export async function resourceRequest(path, options = {}) {
  if (typeof path !== 'string' || !path.startsWith('/') || path.startsWith('//')) {
    throw fixtureError('Unexpected fixture path: ' + path);
  }
  if ((options.method ?? 'GET') !== 'GET') {
    throw fixtureError('Unexpected fixture mutation: ' + options.method + ' ' + path);
  }
  const url = new URL(path, 'https://fixture.invalid');
  if (url.origin !== 'https://fixture.invalid') {
    throw fixtureError('Unexpected fixture origin: ' + url.origin);
  }
  if (url.pathname === '/runtime') {
    return {
      ready: true,
      active_runs: 0,
      active_scripts: 0,
      busy_runs: 0,
      pending_results: 0,
      retrying_persistence: 0,
      ownership_lost: false,
      shutdown: 'running',
      capacity_known: true,
      capacity_limited: false,
      available_disk_mib: 1024,
      minimum_disk_mib: 256,
    };
  }
  if (url.pathname === '/jobs/schedule-preview') {
    return { occurrences: ['2027-01-15T02:00:00Z'] };
  }
  const fields = {
    '/users': 'users',
    '/api-keys': 'keys',
    '/credentials': 'credentials',
    '/hosts': 'hosts',
    '/jobs': 'jobs',
    '/notifications': 'targets',
  };
  const field = fields[url.pathname];
  if (!field) {
    throw fixtureError('Unexpected fixture read: ' + path);
  }
  const rows = globalThis.structuredClone(resources[field]);
  const result = { [field]: rows, page: { total: rows.length, matched: rows.length } };
  if (field === 'keys') {
    result.scopes = [...resources.scopes];
  }
  if (field === 'hosts') {
    result.tags = [...resources.tags];
  }
  return result;
}
