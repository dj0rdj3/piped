import type {
  APIKey,
  Credential,
  Host,
  Job,
  NotificationTarget,
  OutputPage,
  PageMetadata,
  PluginPackage,
  PluginReport,
  PluginResult,
  PluginSecrets,
  PluginInput,
  Run,
  RunView,
  SessionResponse,
  UpdateStatus,
  User,
  UserSettings,
} from './contracts.d.ts';

export interface HostInput {
  name: string;
  address: string;
  port: number;
  username: string;
  credential_id: string;
  password?: string;
  run_as_sudo: boolean;
  sudo_password?: string;
  tags: string[];
  version: number;
}
export interface SecretChange {
  name: string;
  value?: string;
}
export interface JobInput {
  name: string;
  script: string;
  host_ids: string[];
  host_tags: string[];
  excluded_host_ids: string[];
  execution_mode: string;
  run_as_sudo: boolean;
  stop_on_failure: boolean;
  version: number;
  secrets?: SecretChange[];
  schedule?: { cron: string; enabled: boolean };
  notification_target_ids?: string[];
  notification_policy?: 'always' | 'non_success';
  copy_from?: { id: string; version: number };
}
export interface NotificationInput {
  name: string;
  type: string;
  method: string;
  body: string;
  content_type: string;
  enabled: boolean;
  default_enabled: boolean;
  version: number;
  endpoint?: { url: string; headers?: Record<string, string> };
  secrets?: SecretChange[];
}
export interface PluginConnectionInput {
  version: number;
  secrets: { name: string; value?: string; remove?: boolean }[];
  verify_certificates?: Record<string, boolean>;
}
export interface RuntimeStatus {
  ready: boolean;
  active_runs: number;
  active_scripts: number;
  busy_runs: number;
  pending_results: number;
  retrying_persistence: number;
  capacity_known: boolean;
  capacity_limited: boolean;
  available_disk_mib: number;
  minimum_disk_mib: number;
  ownership_lost: boolean;
  shutdown: string;
}
type Contract<Body, Result> = { body: Body; result: Result };
type Read<Result> = Contract<never, Result>;
type VersionInput = { version: number };
type PasswordInput = { current_password: string };
type EmptyInput = Record<string, never>;

// Route names mirror Go's public JSON handlers. Reading and mutating a
// collection have separate contracts; a list can never return a write token.
export interface APIContracts {
  'GET /health': Read<{ status: string }>;
  'GET /ready': Read<{ status: string; version: string }>;
  'GET /runtime': Read<RuntimeStatus>;
  'GET /auth/me': Read<SessionResponse>;
  'POST /auth/login': Contract<{ username: string; password: string }, SessionResponse>;
  'POST /auth/logout': Contract<undefined, null>;
  'GET /update': Read<UpdateStatus>;
  'POST /update': Contract<{ version: string }, { accepted: boolean }>;
  'GET /users': Read<{ users: User[] } & PageMetadata>;
  'POST /users': Contract<PasswordInput & { username: string; password: string }, { user: User }>;
  'DELETE /users/{id}': Contract<PasswordInput, null>;
  'POST /users/{id}/password': Contract<PasswordInput & { password: string }, null>;
  'PUT /settings': Contract<UserSettings, { settings: UserSettings }>;
  'GET /api-keys': Read<{ keys: APIKey[]; scopes: string[] } & PageMetadata>;
  'POST /api-keys': Contract<
    PasswordInput & { name: string; scopes: string[]; expires_in_hours: number },
    { key: APIKey; token: string }
  >;
  'DELETE /api-keys/{id}': Contract<PasswordInput, null>;
  'GET /credentials': Read<{ credentials: Credential[] } & PageMetadata>;
  'POST /credentials': Contract<
    { name: string; mode: string; private_key?: string; public_key?: string; passphrase?: string },
    { credential: Credential }
  >;
  'PATCH /credentials/{id}': Contract<{ name: string }, null>;
  'DELETE /credentials/{id}': Contract<EmptyInput, null>;
  'GET /hosts': Read<{ hosts: Host[] } & PageMetadata>;
  'POST /hosts': Contract<HostInput, { host: Host }>;
  'PUT /hosts/{id}': Contract<HostInput, { host: Host }>;
  'DELETE /hosts/{id}': Contract<VersionInput, null>;
  'GET /notifications': Read<{ targets: NotificationTarget[] } & PageMetadata>;
  'POST /notifications': Contract<NotificationInput, { target: NotificationTarget }>;
  'PUT /notifications/{id}': Contract<NotificationInput, { target: NotificationTarget }>;
  'DELETE /notifications/{id}': Contract<VersionInput, null>;
  'GET /jobs': Read<{ jobs: Job[]; server_timezone: string } & PageMetadata>;
  'GET /jobs/schedule-preview': Read<{ occurrences: string[] }>;
  'POST /jobs': Contract<JobInput, { job: Job }>;
  'PUT /jobs/{id}': Contract<JobInput, { job: Job }>;
  'DELETE /jobs/{id}': Contract<VersionInput, null>;
  'POST /jobs/{id}/run': Contract<
    { version: number; request_id: string; job_id?: string },
    { run: Run }
  >;
  'GET /jobs/{id}/runs': Read<{ runs: Run[] }>;
  'GET /runs/{run}': Read<RunView>;
  'GET /runs/{run}/hosts/{host}/output': Read<OutputPage>;
  'POST /runs/{run}/hosts/{host}/input': Contract<{ data: string }, null>;
  'POST /runs/{run}/hosts/{host}/cancel': Contract<EmptyInput, null>;
  'POST /runs/{run}/hosts/{host}/host-key': Contract<
    { fingerprint: string; accept: boolean },
    null
  >;
  'GET /plugins': Read<{ plugins: PluginPackage[] }>;
  'GET /plugins/{plugin}/configurations': Read<{ configurations: PluginPackage[] }>;
  'POST /plugins/{plugin}/configurations': Contract<{ name: string }, PluginPackage>;
  'DELETE /plugins/{plugin}/configurations/{configuration}': Contract<undefined, null>;
  'GET /plugins/{plugin}/secrets': Read<PluginSecrets>;
  'PUT /plugins/{plugin}/secrets': Contract<PluginConnectionInput, PluginSecrets>;
  'POST /plugins/{plugin}/connection-test': Contract<PluginConnectionInput, null>;
  'POST /plugins/{plugin}/actions/{action}/preview': Contract<
    PluginConnectionInput & { input: PluginInput },
    PluginResult
  >;
  'GET /plugins/{plugin}/reports/{action}': Read<PluginReport>;
  'POST /plugins/{plugin}/actions/{action}': Contract<{ input: PluginInput }, PluginResult>;
}

export type MutationMethod = 'POST' | 'PUT' | 'PATCH' | 'DELETE';
type Method = 'GET' | MutationMethod;
type PathPattern<P extends string> = P extends `${infer Prefix}{${string}}${infer Rest}`
  ? `${Prefix}${string}${PathPattern<Rest>}`
  : P;
export type APIPath<M extends Method = Method> = {
  [K in keyof APIContracts]: K extends `${M} ${infer P}`
    ? PathPattern<P> | `${PathPattern<P>}?${string}`
    : never;
}[keyof APIContracts];
type WithoutQuery<P extends string> = P extends `${infer Base}?${string}` ? Base : P;
type SegmentMatches<P extends string, R extends string> = R extends `{${string}}`
  ? P extends ''
    ? false
    : true
  : P extends R
    ? true
    : false;
// Match one parameter segment at a time. A broad /runs/{run} must never
// accidentally classify /runs/id/hosts/id/output as a run detail response.
type PathMatches<P extends string, R extends string> = P extends `${infer First}/${infer Rest}`
  ? R extends `${infer Head}/${infer Tail}`
    ? SegmentMatches<First, Head> extends true
      ? PathMatches<Rest, Tail>
      : false
    : false
  : R extends `${string}/${string}`
    ? false
    : SegmentMatches<P, R>;
type Route<P extends string, M extends Method> = P extends unknown
  ? {
      [K in keyof APIContracts]: K extends `${M} ${infer Pattern}`
        ? PathMatches<WithoutQuery<P>, Pattern> extends true
          ? K
          : never
        : never;
    }[keyof APIContracts]
  : never;
export type ValidPath<P extends string, M extends Method> = P extends unknown
  ? [Route<P, M>] extends [never]
    ? never
    : P
  : never;
export type APIResponse<P extends string, M extends Method = 'GET'> = APIContracts[Route<
  P,
  M
>]['result'];
type Intersection<U> = (U extends unknown ? (value: U) => void : never) extends (
  value: infer I,
) => void
  ? I
  : never;
// A union of destinations must satisfy every possible request body. Callers
// should narrow the destination before sending different kinds of writes.
type Body<P extends string, M extends MutationMethod> = Intersection<
  APIContracts[Route<P, M>]['body']
>;
export interface ReadOptions {
  method?: 'GET';
  signal?: AbortSignal;
  body?: never;
}
export type WriteOptions<P extends string, M extends MutationMethod> = M extends MutationMethod
  ? [Route<P, M>] extends [never]
    ? never
    : { method: M; signal?: AbortSignal } & (undefined extends Body<P, M>
        ? { body?: undefined }
        : { body: Body<P, M> })
  : never;
export interface APIClient {
  <const P extends APIPath<'GET'>>(
    path: P & ValidPath<P, 'GET'>,
    options?: ReadOptions,
  ): Promise<APIResponse<P>>;
  <const P extends APIPath<MutationMethod>, const M extends MutationMethod>(
    path: P & ValidPath<P, M>,
    options: { method: M } & WriteOptions<P, NoInfer<M>>,
  ): Promise<APIResponse<P, M>>;
}
