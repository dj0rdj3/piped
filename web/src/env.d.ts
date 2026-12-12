declare const __PIPED_DEVELOPMENT__: boolean;
declare const __PIPED_PLUGIN_WORKER__: string;

interface Document {
  modelContext?: import('./integrations/webmcp.ts').ModelContext;
}
