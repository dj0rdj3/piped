import { execFile } from 'node:child_process';
import { readFile, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { createHash, randomUUID } from 'node:crypto';
import { setTimeout } from 'node:timers/promises';
import { promisify } from 'node:util';
import { expect, onTestFinished, test } from 'vitest';

const run = promisify(execFile);
const root = path.resolve('..');
const images = [
  ['debian:stable-slim', 'apt-get update -qq && apt-get install -y -qq curl ca-certificates'],
  [
    'ubuntu:latest',
    'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl ca-certificates',
  ],
  [
    'fedora:latest',
    'dnf install -y ca-certificates && (command -v curl >/dev/null || dnf install -y curl)',
  ],
  ['alpine:latest', 'apk add --no-cache curl ca-certificates'],
  ['archlinux:latest', 'pacman -Syu --needed --noconfirm curl ca-certificates'],
  ['opensuse/leap:latest', 'zypper --non-interactive install curl ca-certificates'],
  [
    'rockylinux:9',
    'dnf install -y ca-certificates && (command -v curl >/dev/null || dnf install -y curl)',
  ],
];

test.skipIf(process.env.PIPED_INSTALL_CONTAINER_TESTS !== '1')(
  'installs a real verified release across major Linux distributions',
  async () => {
    const results = [];
    const script = await readFile(path.join(root, 'install.sh'));
    const snapshot = await mkdtemp(path.join(os.tmpdir(), 'piped-install-snapshot-'));
    onTestFinished(() => rm(snapshot, { recursive: true, force: true }));
    const snapshotPath = path.join(snapshot, 'install.sh');
    await writeFile(snapshotPath, script, { mode: 0o644 });
    await mkdir(path.join(root, 'test-results'), { recursive: true });
    for (const [image, packages] of images) {
      const name = 'piped-install-' + randomUUID();
      const result = { image, status: 'failed' };
      const present = await run('docker', ['image', 'inspect', image]).then(
        () => true,
        () => false,
      );
      try {
        // Pin a published historical release so this also runs before new assets exist.
        const command = [
          'set -eu',
          packages,
          'sh /install.sh --version v1.0.0-beta7',
          'test -x /usr/local/lib/piped/piped',
          'test -L /usr/local/bin/piped',
          'test "$(readlink /usr/local/bin/piped)" = /usr/local/lib/piped/piped',
          'piped --help',
          'test "$(stat -c %a /usr/local/lib/piped)" = 755',
          'test "$(stat -c %a /usr/local/lib/piped/piped)" = 755',
          'test "$(stat -c %u:%g /usr/local/lib/piped)" = "$(id -u):$(id -g)"',
          'test "$(stat -c %u:%g /usr/local/lib/piped/piped)" = "$(id -u):$(id -g)"',
          'test "$(stat -c %a /var/lib/piped)" = 700',
          'test -z "$(ls -A /var/lib/piped)"',
          '/usr/local/lib/piped/piped --help',
          'if sh /install.sh --version v1.0.0-beta7; then exit 1; fi',
          'printf "PIPED_INSTALL_OK\\n" > /piped-install-ready',
          'exec sleep 600',
        ].join('\n');
        await run(
          'docker',
          [
            'create',
            '--name',
            name,
            '--memory',
            '768m',
            '--memory-swap',
            '768m',
            '--cpus',
            '1',
            '--pids-limit',
            '128',
            '--log-driver',
            'local',
            '--log-opt',
            'max-size=1m',
            '--log-opt',
            'max-file=2',
            image,
            '/bin/sh',
            '-c',
            command,
          ],
          { timeout: 180000, maxBuffer: 1024 * 1024 },
        );
        // Copy only the installer, never checkout configuration, databases, or caches.
        await run('docker', ['cp', snapshotPath, name + ':/install.sh']);
        await run('docker', ['start', name]);
        const deadline = Date.now() + 600000;
        let ready = false;
        while (Date.now() < deadline) {
          ready = await run('docker', [
            'exec',
            name,
            '/bin/sh',
            '-c',
            'test -f /piped-install-ready',
          ]).then(
            () => true,
            () => false,
          );
          if (ready) {
            break;
          }
          const state = JSON.parse((await run('docker', ['inspect', name])).stdout)[0].State;
          if (!state.Running) {
            break;
          }
          await setTimeout(1000);
        }
        const logs = await run('docker', ['logs', name], { maxBuffer: 4 * 1024 * 1024 });
        expect(ready, image + ': ' + logs.stdout + logs.stderr).toBe(true);
        const inspect = JSON.parse((await run('docker', ['inspect', name])).stdout)[0];
        expect(inspect.State.OOMKilled, image).toBe(false);
        expect(logs.stdout, image).toContain('piped-amd64: OK');
        const unprivileged = await run('docker', [
          'exec',
          '--user',
          '10001:10001',
          '--workdir',
          '/tmp',
          name,
          '/usr/local/lib/piped/piped',
          '--help',
        ]);
        expect(unprivileged.stdout + unprivileged.stderr, image).toContain('piped');
        const userInstall = await run(
          'docker',
          [
            'exec',
            '--user',
            '10001:10001',
            '--workdir',
            '/tmp',
            name,
            '/bin/sh',
            '-c',
            [
              'set -eu',
              'mkdir -p /tmp/piped-user/bin /tmp/piped-user/links',
              'sh /install.sh --version v1.0.0-beta7 --bin-directory /tmp/piped-user/bin --link-directory /tmp/piped-user/links --data-directory /tmp/piped-user/data',
              'test "$(stat -c %u:%g /tmp/piped-user/bin)" = 10001:10001',
              'test "$(stat -c %u:%g /tmp/piped-user/bin/piped)" = 10001:10001',
              'test "$(stat -c %a /tmp/piped-user/bin)" = 755',
              'test "$(stat -c %a /tmp/piped-user/bin/piped)" = 755',
              'test -w /tmp/piped-user/bin',
              'PATH=/tmp/piped-user/links:$PATH piped --help',
            ].join('\n'),
          ],
          { timeout: 360000, maxBuffer: 4 * 1024 * 1024 },
        );
        expect(userInstall.stdout + userInstall.stderr, image).toContain('piped');

        result.status = 'passed';
        result.image_id = inspect.Image;
        result.installer_bytes = script.length;
        result.installer_sha256 = createHash('sha256').update(script).digest('hex');
        result.unprivileged_binary_execution = 'passed';
        result.unprivileged_installation_ownership_and_command = 'passed';
      } catch (error) {
        result.error = String(error);
        throw error;
      } finally {
        await run('docker', ['rm', '--force', '--volumes', name]).catch(() => {});
        if (!present) {
          await run('docker', ['image', 'rm', image]).catch(() => {});
        }
        results.push(result);
        await writeFile(
          path.join(root, 'test-results/install-containers.json'),
          JSON.stringify(results, null, 2) + '\n',
        );
      }
    }
  },
  30 * 60 * 1000,
);
