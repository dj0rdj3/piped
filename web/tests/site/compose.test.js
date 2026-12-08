import { readFile } from 'node:fs/promises';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import { expect, test } from 'vitest';

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../..');

async function source(name) {
  return readFile(path.join(root, name), 'utf8');
}

async function guide() {
  return new window.DOMParser().parseFromString(
    await source('web/site/docs/index.html'),
    'text/html',
  );
}

test('Compose examples in both complete installation guides match the shared deployment file', async () => {
  const canonical = (await source('compose.yaml')).trim();
  const document = await guide();
  expect(document.getElementById('docker-compose').textContent.trim()).toBe(canonical);
  const operations = await source('docs/OPERATIONS.md');
  expect(operations.match(/```yaml\n([\s\S]*?)\n```/)[1].trim()).toBe(canonical);
});

test('the Compose service preserves private networking, storage, user and container defenses', async () => {
  const compose = await source('compose.yaml');
  expect(compose).toContain('ghcr.io/dj0rdj3/piped:beta');
  expect(compose).toMatch(/user: ["']\$\{PIPED_UID:\?[^}]+\}:\$\{PIPED_GID:\?[^}]+\}["']/);
  expect(compose).toMatch(/restart: unless-stopped/);
  expect(compose).toMatch(/cap_drop:\s+- ALL/);
  expect(compose).toContain('no-new-privileges:true');
  expect(compose).toContain('127.0.0.1:8080:8080');
  expect(compose).toContain('/var/lib/piped:/var/lib/piped');
  expect(compose).toContain('/etc/localtime:/etc/localtime:ro');
  expect(compose).toMatch(/logging:\s+driver: local/);
  expect(compose).toMatch(/max-size: ["']10m["']/);
  expect(compose).toMatch(/max-file: ["']3["']/);
  const application = compose.split('\n  piped-updater:')[0];
  expect(application).not.toMatch(/docker\.sock|privileged:|network_mode:|env_file:|\$\{PWD/);
  expect(application).toContain("io.piped.compose.updates: 'true'");
  expect(application).toContain("test: ['CMD', '/usr/local/bin/piped', 'healthcheck']");
  expect(application).toContain('interval: 10s');
  expect(application).toContain('timeout: 3s');
  expect(application).toContain('start_period: 30s');
  expect(application).toContain('retries: 3');
  const companion = compose.split('\n  piped-updater:')[1];
  expect(companion).toContain('--compose-directory');
  expect(companion).toContain('container_name: piped-updater');
  expect(companion).toContain('--updater-container');
  expect(companion).toContain('.piped-updater-state');
  expect(companion).toContain('/var/run/docker.sock');
  expect(companion).toContain('PIPED_DOCKER_GID');
  expect(companion).toMatch(/healthcheck:\s+disable: true/);
  expect(companion).not.toContain('service_healthy');
});

test('Compose initialization runs without published service ports and retains private data permissions', async () => {
  const document = await guide();
  const prepare = document.getElementById('docker-prepare').textContent;
  expect(prepare).toContain('mkdir -p ~/piped-compose');
  expect(prepare).toContain('export PIPED_UID="$(id -u)" PIPED_GID="$(id -g)"');
  expect(prepare).toContain('sudo install -d -m 700 -o "$(id -u)" -g "$(id -g)" /var/lib/piped');
  expect(document.getElementById('docker-init').textContent).toBe(
    'docker compose pull piped\ndocker compose run --rm --no-deps piped keygen',
  );
  const start = document.getElementById('docker-run').textContent;
  expect(start).toBe('docker compose run --rm --no-deps piped register\ndocker compose up -d');
  expect(start).not.toContain('--service-ports');
  const dockerText = document.getElementById('docker').textContent.replace(/\s+/g, ' ');
  expect(dockerText).toContain("do not use it as Compose's env_file");
  expect(dockerText).toContain('docker compose logs -f piped');
  expect(dockerText).toContain('docker compose stop piped');
});

test('deployment documentation uses Compose for normal services and keeps build and recovery commands distinct', async () => {
  for (const filename of ['README.md', 'DEV.md', 'docs/OPERATIONS.md']) {
    const text = await source(filename);
    expect(text, filename).toContain('docker compose up -d');
    expect(text, filename).toContain('docker compose run --rm --no-deps piped register');
    expect(text, filename).not.toMatch(/docker run -d --name piped(?:\s|$)/);
  }
  const development = await source('DEV.md');
  expect(development).toContain('PIPED_IMAGE=piped:local');
  expect(development).toContain('docker buildx build');
  const operations = await source('docs/OPERATIONS.md');
  expect(operations).toContain('**standalone container not managed by Compose**');
  expect(operations).toContain('docker run -d --name piped-updater');
  expect(operations).toContain('dst=/restore.piped-backup,readonly');
  expect(operations).toContain('PIPED_ENV_FILE: /var/lib/piped/restored/.env');
});

test('Compose UI updates retain managed immutable image pins and recovery', async () => {
  const document = await guide();
  const upgrades = document.getElementById('upgrades').textContent.replace(/\s+/g, ' ');
  expect(upgrades).toContain('Compose installation also supports UI updates');
  expect(upgrades).toContain('compose.override.yaml');
  expect(upgrades).toContain('verified immutable image digests for both services');
  expect(upgrades).toContain('will not revert to the base tag');
  expect(upgrades).toContain('The entire update finishes from the UI');
  expect(upgrades).toContain('no subsequent Compose command is needed');
  expect(upgrades).toContain('automatically allocated ports are refused');
  expect(upgrades).toContain('Existing custom overrides are refused');
  expect(upgrades).toContain('Subsequent UI updates replace the same managed override');
  expect(upgrades).toContain('Failed updates restore the immediately previous pins');
  const operations = await source('docs/OPERATIONS.md');
  expect(operations).toContain('a private, generated `compose.override.yaml`');
  expect(operations).toContain('both previous containers and their pinned images');
  expect(operations).toContain('no subsequent `docker compose up -d` is needed');
  expect(operations).toContain('--updater-container piped-updater');
  expect(operations).toContain('Do not omit it with an explicit `-f compose.yaml`');
  const development = await source('DEV.md');
  expect(development).toContain('docker compose up -d piped');
  expect(development).toContain('Source builds do not self-update');
});
