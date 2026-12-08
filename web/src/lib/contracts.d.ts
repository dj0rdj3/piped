// Public transport values. Secret values never belong on readable resources.
export type ResourceID = string;
export type JSONValue =
  null | boolean | number | string | JSONValue[] | { [key: string]: JSONValue };
export interface UserSettings {
  accent_color: string;
  terminal_font: string;
  terminal_font_size: number;
}
export interface User {
  id: number;
  username: string;
  created_at: number;
  settings: UserSettings;
}
export interface Host {
  id: string;
  name: string;
  address: string;
  port: number;
  username: string;
  credential_id: string;
  credential_name: string;
  has_password: boolean;
  run_as_sudo: boolean;
  has_sudo_password: boolean;
  tags: string[];
  version: number;
  created_at: number;
}
export interface Credential {
  id: string;
  name: string;
  public_key: string;
  fingerprint: string;
  algorithm: string;
  has_passphrase: boolean;
  created_at: number;
}
export interface Schedule {
  cron: string;
  enabled: boolean;
}
export interface RunSummary {
  id: string;
  status: string;
  started_at: number;
}
export interface Job {
  id: string;
  name: string;
  script: string;
  host_ids: string[];
  host_tags: string[];
  excluded_host_ids: string[];
  execution_mode: string;
  run_as_sudo: boolean;
  stop_on_failure: boolean;
  version: number;
  created_at: number;
  notification_target_ids: string[];
  secret_names: string[];
  schedule: Schedule;
  latest_run?: RunSummary;
}
export interface NotificationTarget {
  id: string;
  name: string;
  type: string;
  method: string;
  body: string;
  content_type: string;
  enabled: boolean;
  default_enabled: boolean;
  version: number;
  endpoint: { url: string; headers?: Record<string, string> };
  secret_names: string[];
}
export interface APIKey {
  id: string;
  name: string;
  user_id: number;
  username: string;
  scopes: string[];
  created_at: number;
  expires_at: number;
}
export interface SecretInput {
  name: string;
  value: string;
  keep?: boolean;
  original?: string;
}
export type DialogMode =
  | 'create'
  | 'edit'
  | 'delete'
  | 'copy'
  | 'import'
  | 'generate'
  | 'rename'
  | 'public'
  | 'password'
  | 'duplicate';
export interface DialogSelection<T, M extends string = DialogMode> {
  mode: M;
  target?: T;
}
export interface RequestedAction {
  name?: string;
  mode?: DialogMode;
  [key: string]: JSONValue | undefined;
}
export interface RunHost {
  host_id: string;
  name: string;
  address: string;
  port: number;
  status: string;
  message: string;
  exit_code: number | null;
  started_at: number;
  finished_at: number;
}
export interface Run {
  trigger: string;
  scheduled_at: number;
  id: string;
  job_id: string;
  job_name: string;
  execution_mode: string;
  run_as_sudo: boolean;
  stop_on_failure: boolean;
  status: string;
  started_at: number;
  finished_at: number;
  hosts: RunHost[];
}
export interface HostKey {
  host_id: string;
  address: string;
  port: number;
  public_key: string;
  fingerprint: string;
  previous_fingerprint: string;
}
export interface RunView {
  run: Run;
  host_keys: HostKey[];
}
export interface OutputChunk {
  id: number;
  offset?: number;
  data: string;
}
export interface OutputPage {
  chunks: OutputChunk[];
  truncated?: boolean;
  has_more?: boolean;
}
export interface ExecutionSelection {
  jobID: string;
  runID: string;
  hostID: string;
}
export interface PageInfo {
  total: number;
  matched: number;
  next_cursor: string;
}
export interface PageMetadata {
  page?: PageInfo;
  tags?: string[];
}
export interface Release {
  version: string;
  url: string;
  prerelease?: boolean;
}
export interface UpdateStatus {
  current: string;
  available: Release;
  managed: boolean;
  phase: string;
  message: string;
}
export type Emit = (event: string, ...arguments_: unknown[]) => void;
export interface ErrorDetails {
  message: string;
  status?: number;
}
export interface SessionResponse {
  user: User;
  development: boolean;
  updates: boolean;
  server_timezone: string;
}
export interface APIResults {
  '/auth/login': SessionResponse;
  '/auth/me': SessionResponse;
  '/hosts': { hosts: Host[]; host: Host } & PageMetadata;
  '/credentials': { credentials: Credential[]; credential: Credential } & PageMetadata;
  '/jobs': { jobs: Job[]; job: Job; server_timezone: string } & PageMetadata;
  '/users': { users: User[]; user: User } & PageMetadata;
  '/api-keys': { keys: APIKey[]; key: APIKey; token: string; scopes: string[] } & PageMetadata;
  '/notifications': { targets: NotificationTarget[]; target: NotificationTarget } & PageMetadata;
  '/settings': { settings: UserSettings };
  '/update': UpdateStatus;
  '/plugins': { plugins: PluginPackage[] };
  '/jobs/schedule-preview': { occurrences: string[] };
}
export type ResourceLists = APIResults['/hosts'] &
  APIResults['/credentials'] &
  APIResults['/jobs'] &
  APIResults['/users'] &
  APIResults['/api-keys'] &
  APIResults['/notifications'];
export interface RequestOptions {
  method?: string;
  body?: unknown;
  signal?: AbortSignal;
}
export type APIResponse<P extends string> = P extends keyof APIResults
  ? APIResults[P]
  : P extends `${infer Base}?${string}`
    ? Base extends keyof APIResults
      ? APIResults[Base]
      : OutputPage
    : P extends `/plugins/${string}/configurations`
      ? { configurations: PluginPackage[]; configuration: PluginPackage }
      : P extends `/plugins/${string}/secrets`
        ? PluginSecrets
        : P extends `/plugins/${string}/reports/${string}`
          ? PluginReport
          : P extends `/plugins/${string}/actions/${string}`
            ? PluginResult
            : P extends `/jobs/${string}/run`
              ? { run: Run }
              : P extends `/jobs/${string}/runs`
                ? { runs: Run[] }
                : P extends `/runs/${string}/output${string}`
                  ? OutputPage
                  : P extends `/runs/${string}`
                    ? RunView
                    : unknown;
export type APIClient = <P extends string>(
  path: P,
  options?: RequestOptions,
) => Promise<APIResponse<P>>;

export interface SecretRow {
  key: number;
  name: string;
  value: string;
  stored: boolean;
  remove?: boolean;
}
export interface DialogHandle {
  requestClose(): void;
}
export interface PluginConnection {
  id: string;
  origin_secret: string;
  authorization_secret: string;
  authorization_username_secret?: string;
  insecure_skip_verify?: boolean;
  paths: string[];
}
export interface PluginField {
  id: string;
  label: string;
  type: string;
  required?: boolean;
  section?: string;
  options?: string;
}
export interface PluginColumn {
  key: string;
  label: string;
  warning?: string;
  warning_emphasis?: boolean;
}
export interface PluginComponent {
  id: string;
  type: string;
  label: string;
  text?: string;
  data?: string;
  action?: string;
  fields?: PluginField[];
  columns?: PluginColumn[];
  document?: string;
  height?: number;
  preview_action?: string;
  after_action?: string;
  clean_label?: string;
  save_connection?: boolean;
  connection_preview_label?: string;
}
export interface PluginView {
  id: string;
  title: string;
  load?: string;
  components: PluginComponent[];
}
export interface PluginManifest {
  api: number;
  id: string;
  name: string;
  version: string;
  description?: string;
  backend?: string;
  capabilities: string[];
  secrets?: string[];
  actions: string[];
  views: PluginView[];
  connections?: PluginConnection[];
  connection_test?: string;
  secret_placeholders?: Record<string, string>;
  reports?: string[];
  configurations?: boolean;
  configuration_sync?: string;
}
export interface PluginPackage {
  manifest: PluginManifest;
  sha256: string;
  enabled: boolean;
  state: string;
  configuration_id?: string;
  configuration_name?: string;
  connection_configured?: boolean;
}
export interface PluginResult {
  data: Record<string, JSONValue>;
  error?: string;
}
export interface PluginReport {
  action: string;
  target_id: string;
  version: number;
  state: string;
  started_at: number;
  finished_at: number;
  notification: string;
}
export interface PluginSecrets {
  verify_certificates?: Record<string, boolean>;
  version: number;
  secret_names: string[];
}
export interface TerminalState {
  text: string;
  cursor: number;
  escape: string;
  trimmed?: boolean;
}
export interface DecodedChunk {
  id: number;
  offset: number;
  bytes: Uint8Array;
}
export interface HistoryBuffer extends TerminalState {
  decoder: TextDecoder;
  chunks: DecodedChunk[];
  hasEarlier: boolean;
}
export interface OutputBuffer extends TerminalState {
  after: number;
  decoder: TextDecoder;
  loaded: boolean;
  chunks: DecodedChunk[];
  bytes: number;
  hasEarlier: boolean;
  history: HistoryBuffer | null;
  complete?: boolean;
  viewport?: { top: number; left: number; following: boolean };
}
export interface ExecutionProps {
  job: Job;
  initialRun?: Run | null;
  initialRunId?: string;
  initialHostId?: string;
}

export type PluginInput = Record<string, JSONValue>;
export interface PluginSecretRow {
  name: string;
  value: string;
  configured: boolean;
  remove: boolean;
  retired: boolean;
}
export type PluginInvoke = (
  action: string,
  input: PluginInput,
  signal?: AbortSignal,
) => Promise<Record<string, JSONValue>>;
export type PluginPreview = (
  action: string,
  input: PluginInput,
  signal: AbortSignal,
) => Promise<PluginResult>;
export interface PluginConnectionHandle {
  save: () => Promise<boolean>;
  preview: PluginPreview;
}
