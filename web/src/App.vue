<script setup lang="ts">
import type { User, RequestedAction } from './lib/contracts.d.ts';
import { computed, nextTick, onMounted, onUnmounted, provide, ref, watch } from 'vue';
import {
  Bell,
  KeyRound,
  KeySquare,
  ListChecks,
  LoaderCircle,
  PanelLeftClose,
  Puzzle,
  RefreshCw,
  Server,
  Terminal,
  Users,
} from '@lucide/vue';
import LoginForm from './features/auth/LoginForm.vue';
import UserMenu from './features/auth/UserMenu.vue';
import SettingsPage from './features/settings/SettingsPage.vue';
import { resolveAccentColor } from './features/settings/accent-colors.ts';
import { defaultSettings, userSettingsKey } from './features/settings/terminal-settings.ts';
import NotificationsPage from './features/notifications/NotificationsPage.vue';
import APIKeysPage from './features/api-keys/APIKeysPage.vue';
import UsersPage from './features/users/UsersPage.vue';
import CredentialsPage from './features/credentials/CredentialsPage.vue';
import HostsPage from './features/hosts/HostsPage.vue';
import JobsPage from './features/jobs/JobsPage.vue';
import PluginsPage from './features/plugins/PluginsPage.vue';
import UpdateNotice from './features/updates/UpdateNotice.vue';
import StorageNotice from './features/capacity/StorageNotice.vue';
import AppButton from './components/ui/AppButton.vue';
import PageHeading from './components/ui/PageHeading.vue';
import StatusMessage from './components/ui/StatusMessage.vue';
import { api } from './lib/api.ts';
import {
  canonicalPath,
  createPageNavigation,
  isPageNavigation,
  routeForPath,
  sessionPath,
} from './lib/routing.ts';
import { confirmDiscardChanges } from './lib/unsaved-changes.ts';

const developmentBuild = __PIPED_DEVELOPMENT__;

const user = ref<User | null>(null);
const userMenu = ref<{ close(): void } | null>(null);
const accentColor = computed(() => resolveAccentColor(user.value?.settings?.accent_color));
provide(
  userSettingsKey,
  computed(() => user.value?.settings ?? defaultSettings),
);
const phase = ref('loading');
const error = ref('');
const loginNotice = ref('');
const loggingOut = ref(false);
const sidebarOpen = ref(false);
const development = ref(false);
const updatesEnabled = ref(false);
const credentialAction = ref<RequestedAction | null>(null);
const hostAction = ref<RequestedAction | null>(null);
const jobAction = ref<RequestedAction | null>(null);
const page = ref(routeForPath(window.location.pathname));
const pageTitles = {
  plugins: 'Plugins',
  notifications: 'Notifications',
  hosts: 'Hosts',
  jobs: 'Jobs',
  users: 'Users',
  'api-keys': 'API Keys',
  credentials: 'Credentials',
  login: 'Sign in',
  settings: 'Settings',
};
const pageTitle = computed(() => (page.value ? pageTitles[page.value] : '') || 'Page not found');
const navigation = createPageNavigation(window, syncRoute, confirmDiscardChanges);

function syncRoute() {
  const { pathname, search, hash } = window.location;
  const path =
    phase.value === 'ready'
      ? sessionPath(window.location, !!user.value)
      : canonicalPath(pathname) + search + hash;

  if (path !== pathname + search + hash) {
    window.history.replaceState(window.history.state, '', path);
  }
  page.value = routeForPath(window.location.pathname);
  sidebarOpen.value = false;
  userMenu.value?.close();
  credentialAction.value = null;
  hostAction.value = null;
  jobAction.value = null;
  error.value = '';
  document.title = pageTitle.value + ' - Piped';
  navigation.remember();
}

function navigate(event: MouseEvent, path: string) {
  if (!isPageNavigation(event)) {
    return;
  }
  event.preventDefault();
  navigation.push(path);
}

function authenticated(account: User, developmentEnabled = false, updates = false) {
  user.value = account;
  development.value = developmentBuild && developmentEnabled;
  updatesEnabled.value = updates;
  phase.value = 'ready';
  loginNotice.value = '';
  syncRoute();
}

function signedOut(message: string, rememberPage = true) {
  user.value = null;
  development.value = false;
  updatesEnabled.value = false;
  sidebarOpen.value = false;
  userMenu.value?.close();
  error.value = '';
  loginNotice.value = message;
  phase.value = 'ready';
  if (!rememberPage) {
    window.history.replaceState(window.history.state, '', '/login');
  }
  syncRoute();
}

async function logout() {
  if (loggingOut.value || !confirmDiscardChanges()) {
    return;
  }
  loggingOut.value = true;
  try {
    await api('/auth/logout', { method: 'POST' });
    signedOut('Signed out.', false);
  } catch (caught) {
    const err = caught as import('./lib/contracts.d.ts').ErrorDetails;
    error.value = err.message;
  } finally {
    loggingOut.value = false;
  }
}

async function checkSession() {
  const account = user.value;
  if (!account) {
    return;
  }
  try {
    await api('/auth/me');
  } catch (caught) {
    const err = caught as import('./lib/contracts.d.ts').ErrorDetails;
    if (err.status === 401 && user.value === account) {
      signedOut('Session expired. Sign in again.');
    }
  }
}

async function initialize() {
  phase.value = 'loading';
  error.value = '';
  try {
    const result = await api('/auth/me');
    authenticated(result.user, result.development, result.updates);
  } catch (caught) {
    const err = caught as import('./lib/contracts.d.ts').ErrorDetails;
    if (err.status === 401) {
      signedOut('');
      return;
    }
    error.value = err.message;
    phase.value = 'error';
  }
}

onMounted(() => {
  syncRoute();
  window.addEventListener('popstate', navigation.pop);
  initialize();
});
onUnmounted(() => window.removeEventListener('popstate', navigation.pop));
watch(sidebarOpen, () => userMenu.value?.close());

if (developmentBuild) {
  watch([user, development], async ([account, enabled], _previous, onCleanup) => {
    if (!account || !enabled) {
      return;
    }
    let stopped = false;
    const registration = new AbortController();
    let unregister = () => {};
    onCleanup(() => {
      stopped = true;
      registration.abort();
      unregister();
    });
    try {
      const { registerWebMCP } = await import('./integrations/webmcp.ts');
      if (stopped) {
        return;
      }
      const stop = await registerWebMCP(document.modelContext, {
        signal: registration.signal,
        request: api,
        navigate: async (path: string) => {
          if (!navigation.push(path)) {
            throw new Error('Navigation cancelled because the form has unsaved changes.');
          }
          await nextTick();
        },
        openCredential: async (action: RequestedAction) => {
          if (!navigation.push('/credentials')) {
            throw new Error('Navigation cancelled because the form has unsaved changes.');
          }
          credentialAction.value = action;
          await nextTick();
        },
        openHost: async (action: RequestedAction) => {
          if (!navigation.push('/hosts')) {
            throw new Error('Navigation cancelled because the form has unsaved changes.');
          }
          hostAction.value = action;
          await nextTick();
        },
        openJob: async (action: RequestedAction) => {
          if (!navigation.push('/jobs')) {
            throw new Error('Navigation cancelled because the form has unsaved changes.');
          }
          jobAction.value = action;
          await nextTick();
        },
        authError: checkSession,
      });
      if (stopped) {
        stop();
      } else {
        unregister = stop;
      }
    } catch {
      if (!stopped) {
        console.warn('Development WebMCP tools could not be registered.');
      }
    }
  });
}
</script>

<template>
  <main
    v-if="phase === 'loading'"
    class="flex min-h-dvh flex-col items-center justify-center gap-5 p-8 text-center"
    aria-live="polite"
  >
    <LoaderCircle
      class="motion-safe:animate-spin"
      :size="26"
    />
    <p>Loading&hellip;</p>
  </main>
  <main
    v-else-if="phase === 'error'"
    class="flex min-h-dvh flex-col items-center justify-center gap-5 p-8 text-center"
  >
    <Terminal :size="30" />
    <h1 class="text-[1.8rem] font-[550] tracking-[-.045em] max-[780px]:text-[1.7rem]">
      Could not open Piped
    </h1>
    <p
      class="text-base leading-relaxed text-muted"
      role="alert"
    >
      {{ error }}
    </p>
    <AppButton
      variant="primary"
      @click="initialize"
    >
      <RefreshCw :size="17" />
      Retry
    </AppButton>
  </main>
  <LoginForm
    v-else-if="!user"
    :notice="loginNotice"
    @authenticated="authenticated"
  />
  <div
    v-else
    :data-accent="accentColor"
    class="flex min-h-dvh"
  >
    <div
      v-if="sidebarOpen"
      class="fixed inset-0 z-[19] bg-black/70 dark:bg-black/80"
      @click="sidebarOpen = false"
    ></div>
    <aside
      class="fixed inset-y-0 left-0 z-20 flex w-56 shrink-0 flex-col border-r border-border bg-surface max-[780px]:w-64 max-[780px]:transition-transform max-[780px]:duration-200 motion-reduce:transition-none"
      :class="
        sidebarOpen
          ? 'visible translate-x-0'
          : 'max-[780px]:invisible max-[780px]:-translate-x-full'
      "
    >
      <div class="flex items-center justify-between px-[1.2rem] py-[1.2rem]">
        <a
          class="flex w-fit items-center gap-[.7rem] text-[1.8rem] font-[750] tracking-[-.08rem] text-foreground no-underline cursor-pointer focus-visible:outline-3 focus-visible:outline-focus focus-visible:outline-offset-4"
          href="/jobs"
          aria-label="Piped home"
          @click="navigate($event, '/jobs')"
        >
          <span
            class="grid size-[2.3rem] place-items-center rounded-[.6rem] bg-accent text-accent-foreground"
          >
            <Terminal :size="22" />
          </span>
          piped
        </a>
        <AppButton
          variant="icon"
          class="min-[781px]:hidden"
          aria-label="Close navigation"
          @click="sidebarOpen = false"
        >
          <PanelLeftClose :size="20" />
        </AppButton>
      </div>
      <nav
        id="main-navigation"
        class="px-3"
        aria-label="Main navigation"
      >
        <StorageNotice
          :key="user.id"
          @signed-out="signedOut('Session expired. Sign in again.')"
        />
        <UpdateNotice
          v-if="updatesEnabled"
          :key="user.id"
          @signed-out="signedOut('Session expired. Sign in again.')"
        />
        <a
          class="flex w-full items-center gap-[.7rem] rounded-lg border-0 p-3 text-left text-sm no-underline cursor-pointer focus-visible:outline-3 focus-visible:outline-focus focus-visible:outline-offset-4"
          href="/jobs"
          :class="
            page === 'jobs'
              ? 'bg-surface-muted font-[550] text-foreground [&>svg]:text-accent-text'
              : 'text-muted hover:bg-surface-hover'
          "
          :aria-current="page === 'jobs' ? 'page' : undefined"
          @click="navigate($event, '/jobs')"
        >
          <ListChecks :size="19" />
          Jobs
        </a>
        <a
          class="flex w-full items-center gap-[.7rem] rounded-lg border-0 p-3 text-left text-sm no-underline cursor-pointer focus-visible:outline-3 focus-visible:outline-focus focus-visible:outline-offset-4"
          href="/hosts"
          :class="
            page === 'hosts'
              ? 'bg-surface-muted font-[550] text-foreground [&>svg]:text-accent-text'
              : 'text-muted hover:bg-surface-hover'
          "
          :aria-current="page === 'hosts' ? 'page' : undefined"
          @click="navigate($event, '/hosts')"
        >
          <Server :size="19" />
          Hosts
        </a>
        <a
          class="flex w-full items-center gap-[.7rem] rounded-lg border-0 p-3 text-left text-sm no-underline cursor-pointer focus-visible:outline-3 focus-visible:outline-focus focus-visible:outline-offset-4"
          href="/credentials"
          :class="
            page === 'credentials'
              ? 'bg-surface-muted font-[550] text-foreground [&>svg]:text-accent-text'
              : 'text-muted hover:bg-surface-hover'
          "
          :aria-current="page === 'credentials' ? 'page' : undefined"
          @click="navigate($event, '/credentials')"
        >
          <KeyRound :size="19" />
          Credentials
        </a>
        <a
          class="flex w-full items-center gap-[.7rem] rounded-lg border-0 p-3 text-left text-sm no-underline cursor-pointer focus-visible:outline-3 focus-visible:outline-focus focus-visible:outline-offset-4"
          href="/notifications"
          :class="
            page === 'notifications'
              ? 'bg-surface-muted font-[550] text-foreground [&>svg]:text-accent-text'
              : 'text-muted hover:bg-surface-hover'
          "
          :aria-current="page === 'notifications' ? 'page' : undefined"
          @click="navigate($event, '/notifications')"
        >
          <Bell :size="19" />
          Notifications
        </a>
        <a
          class="flex w-full items-center gap-[.7rem] rounded-lg border-0 p-3 text-left text-sm no-underline cursor-pointer focus-visible:outline-3 focus-visible:outline-focus focus-visible:outline-offset-4"
          href="/users"
          :class="
            page === 'users'
              ? 'bg-surface-muted font-[550] text-foreground [&>svg]:text-accent-text'
              : 'text-muted hover:bg-surface-hover'
          "
          :aria-current="page === 'users' ? 'page' : undefined"
          @click="navigate($event, '/users')"
        >
          <Users :size="19" />
          Users
        </a>
        <a
          class="flex w-full items-center gap-[.7rem] rounded-lg border-0 p-3 text-left text-sm no-underline cursor-pointer focus-visible:outline-3 focus-visible:outline-focus focus-visible:outline-offset-4"
          href="/api-keys"
          :class="
            page === 'api-keys'
              ? 'bg-surface-muted font-[550] text-foreground [&>svg]:text-accent-text'
              : 'text-muted hover:bg-surface-hover'
          "
          :aria-current="page === 'api-keys' ? 'page' : undefined"
          @click="navigate($event, '/api-keys')"
        >
          <KeySquare :size="19" />
          API Keys
        </a>
        <a
          href="/plugins"
          class="flex w-full items-center gap-[.7rem] rounded-lg border-0 p-3 text-left text-sm no-underline cursor-pointer focus-visible:outline-3 focus-visible:outline-focus focus-visible:outline-offset-4"
          :class="
            page === 'plugins'
              ? 'bg-surface-muted font-[550] text-foreground [&>svg]:text-accent-text'
              : 'text-muted hover:bg-surface-hover'
          "
          :aria-current="page === 'plugins' ? 'page' : undefined"
          @click="navigate($event, '/plugins')"
        >
          <Puzzle :size="19" />
          Plugins
        </a>
      </nav>
      <UserMenu
        ref="userMenu"
        :user="user"
        :logging-out="loggingOut"
        :settings-active="page === 'settings'"
        @navigate="navigate"
        @logout="logout"
      />
    </aside>
    <div class="ml-56 flex min-w-0 flex-1 flex-col max-[780px]:ml-0">
      <StatusMessage
        v-if="error"
        variant="error"
        class="mx-6"
      >
        {{ error }}
      </StatusMessage>
      <PluginsPage
        v-if="page === 'plugins'"
        :key="user.id"
        @open-navigation="sidebarOpen = true"
        @signed-out="signedOut('Session expired. Sign in again.')"
      />
      <SettingsPage
        v-else-if="page === 'settings'"
        :key="user.id"
        :current-user="user"
        @saved="user.settings = $event"
        @open-navigation="sidebarOpen = true"
        @signed-out="signedOut('Session expired. Sign in again.')"
      />
      <UsersPage
        v-else-if="page === 'users'"
        :current-user="user"
        @open-navigation="sidebarOpen = true"
        @signed-out="signedOut"
        @auth-error="checkSession"
      />
      <APIKeysPage
        v-else-if="page === 'api-keys'"
        @open-navigation="sidebarOpen = true"
        @signed-out="signedOut('Session expired. Sign in again.')"
        @auth-error="checkSession"
      />
      <NotificationsPage
        v-else-if="page === 'notifications'"
        @open-navigation="sidebarOpen = true"
        @signed-out="signedOut('Session expired. Sign in again.')"
        @auth-error="checkSession"
      />
      <CredentialsPage
        v-else-if="page === 'credentials'"
        :requested-action="credentialAction"
        @open-navigation="sidebarOpen = true"
        @signed-out="signedOut('Session expired. Sign in again.')"
        @auth-error="checkSession"
      />
      <HostsPage
        v-else-if="page === 'hosts'"
        :requested-action="hostAction"
        @open-navigation="sidebarOpen = true"
        @signed-out="signedOut('Session expired. Sign in again.')"
        @auth-error="checkSession"
      />
      <JobsPage
        v-else-if="page === 'jobs'"
        :current-user-id="user.id"
        :requested-action="jobAction"
        @open-navigation="sidebarOpen = true"
        @signed-out="signedOut('Session expired. Sign in again.')"
        @auth-error="checkSession"
      />
      <main
        v-else
        class="mx-auto w-full max-w-[86rem] p-6 max-[780px]:p-[1.1rem]"
      >
        <PageHeading
          title="Page not found"
          title-id="not-found-title"
          @open-navigation="sidebarOpen = true"
        />
        <a
          href="/jobs"
          class="inline-flex items-center gap-1.5 border-0 bg-transparent p-0 text-sm text-muted hover:underline cursor-pointer focus-visible:outline-3 focus-visible:outline-focus focus-visible:outline-offset-4"
          @click="navigate($event, '/jobs')"
        >
          Go to Jobs
        </a>
      </main>
    </div>
  </div>
</template>
