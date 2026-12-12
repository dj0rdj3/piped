import { execFile } from 'node:child_process';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import process from 'node:process';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import path from 'node:path';
import { expect, onTestFinished, test } from 'vitest';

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

test('the quickstart downloads the shared Compose file and operations retains the complete reference', async () => {
  const canonical = (await source('compose.yaml')).trim();
  const document = await guide();
  expect(document.getElementById('docker-compose').textContent.trim()).toBe(
    'curl -fL -o compose.yaml https://raw.githubusercontent.com/dj0rdj3/piped/main/compose.yaml',
  );
  const operations = await source('docs/OPERATIONS.md');
  expect(operations.match(/```yaml\n([\s\S]*?)\n```/)[1].trim()).toBe(canonical);
});

test.each(['success', 'download-failure'])(
  'the documented Compose download handles %s',
  async (mode) => {
    const fixture = await mkdtemp(path.join(os.tmpdir(), 'piped-compose-download-'));
    onTestFinished(() => rm(fixture, { recursive: true, force: true }));
    const mock = await source('web/tests/site/fixtures/install-command.sh');
    await writeFile(path.join(fixture, 'curl'), mock, { mode: 0o700 });
    const document = await guide();
    const execution = promisify(execFile)(
      'bash',
      ['-c', document.getElementById('docker-compose').textContent],
      {
        cwd: fixture,
        env: {
          ...process.env,
          PATH: fixture + ':' + process.env.PATH,
          PIPED_TEST_MODE: mode,
          PIPED_TEST_COMPOSE: path.join(root, 'compose.yaml'),
        },
      },
    );
    if (mode === 'success') {
      await execution;
      expect(await readFile(path.join(fixture, 'compose.yaml'), 'utf8')).toBe(
        await source('compose.yaml'),
      );
    } else {
      await expect(execution).rejects.toThrow();
      await expect(readFile(path.join(fixture, 'compose.yaml'))).rejects.toMatchObject({
        code: 'ENOENT',
      });
    }
  },
);

test('the Compose service preserves private networking, storage, user and container defenses', async () => {
  const compose = await source('compose.yaml');
  expect(compose).toContain('ghcr.io/dj0rdj3/piped:latest');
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
  expect(application).toContain('stop_grace_period: 1m');
  expect(application).toContain('mem_limit: 1g');
  expect(application).toContain('memswap_limit: 1g');
  expect(application).toContain('cpus: 2');
  expect(application).toContain('pids_limit: 256');
  expect(application).toContain('GOMEMLIMIT: 768MiB');
  expect(application).not.toMatch(/docker\.sock|privileged:|network_mode:|env_file:|\$\{PWD/);
  expect(application).toContain("io.piped.compose.updates: 'true'");
  expect(application).toContain("test: ['CMD', '/usr/local/bin/piped', 'healthcheck']");
  expect(application).toContain('interval: 10s');
  expect(application).toContain('timeout: 3s');
  expect(application).toContain('start_period: 30s');
  expect(application).toContain('retries: 3');
  const companion = compose.split('\n  piped-updater:')[1];
  expect(companion).toContain('--compose-directory');
  expect(companion).toContain('mem_limit: 1g');
  expect(companion).toContain('memswap_limit: 1g');
  expect(companion).toContain('cpus: 1');
  expect(companion).toContain('pids_limit: 128');
  expect(companion).toContain('GOMEMLIMIT: 768MiB');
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
  expect(dockerText).toContain("never use the private file as Compose's env_file");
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
  expect(operations).toContain('docker compose run --rm --no-deps');
  expect(operations).toContain('/secure/installation.piped-backup:/restore.piped-backup:ro');
  expect(operations).toContain('PIPED_ENV_FILE: /var/lib/piped/restored/.env');
});

test('Compose UI updates retain managed immutable image pins and recovery', async () => {
  const document = new window.DOMParser().parseFromString(
    await source('web/site/docs/maintenance/index.html'),
    'text/html',
  );
  const upgrades = document.getElementById('upgrades').textContent.replace(/\s+/g, ' ');
  expect(upgrades).toContain(
    'Compose installation updates both the app and its companion from the UI',
  );
  expect(upgrades).toContain('compose.override.yaml');
  expect(upgrades).toContain('verified, immutable image digests for both services');
  expect(upgrades).toContain('rather than revert to the base tag');
  expect(upgrades).toContain('You do not need to run Compose afterward');
  expect(upgrades).toContain('automatically allocated ports are refused');
  expect(upgrades).toContain('Existing custom overrides are refused');
  expect(upgrades).toContain('Later updates reuse the same override');
  expect(upgrades).toContain(
    'a failed update restores the immediately previous containers and image pins',
  );
  expect(upgrades).toContain(
    'Another update waits until cleanup is confirmed, even if the companion restarts',
  );
  const operations = (await source('docs/OPERATIONS.md')).replace(/\s+/g, ' ');
  expect(operations).toContain('a private `compose.override.yaml`');
  expect(operations).toContain('restores both previous containers and image pins');
  expect(operations).toContain('no later `docker compose up -d` is needed');
  expect(operations).toContain('--updater-container piped-updater');
  expect(operations).toContain('Do not omit it with `-f compose.yaml`');
  const development = (await source('DEV.md')).replace(/\s+/g, ' ');
  expect(development).toContain('docker compose up -d piped');
  expect(development).toContain('Source builds do not self-update');
});
