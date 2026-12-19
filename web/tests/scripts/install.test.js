import { execFile } from 'node:child_process';
import { createHash } from 'node:crypto';
import {
  chmod,
  mkdir,
  mkdtemp,
  open,
  readFile,
  readlink,
  readdir,
  rm,
  stat,
  symlink,
  writeFile,
} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';
import { expect, onTestFinished, test } from 'vitest';

const run = promisify(execFile);
const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../..');
const installer = path.join(root, 'install.sh');
const payload = '#!/bin/sh\nprintf "must not run during installation\\n" >&2\nexit 79\n';
const digest = createHash('sha256').update(payload).digest('hex');
const tools = [
  'sh',
  'cat',
  'uname',
  'curl',
  'sha256sum',
  'awk',
  'grep',
  'tr',
  'mktemp',
  'wc',
  'id',
  'mkdir',
  'dirname',
  'stat',
  'cp',
  'chmod',
  'chown',
  'ln',
  'rm',
  'rmdir',
];
const mocked = new Set([
  'uname',
  'curl',
  'id',
  'stat',
  'chown',
  'cp',
  'ln',
  'sha256sum',
  'chmod',
  'mktemp',
]);

async function fixture(options = {}) {
  const directory = await mkdtemp(path.join(os.tmpdir(), 'piped-installer-test-'));
  onTestFinished(() => rm(directory, { recursive: true, force: true }));
  const mocks = path.join(directory, 'tools');
  const real = path.join(directory, 'real');
  const bin = path.join(directory, 'bin');
  const links = path.join(directory, 'links');
  const temporary = path.join(directory, 'temporary');
  for (const name of [mocks, real, bin, links, temporary]) {
    await mkdir(name, { mode: 0o700 });
  }
  const mock = await readFile(path.join(root, 'web/tests/scripts/fixtures/installer-command.sh'));
  for (const tool of tools) {
    const location = (
      await run('/bin/sh', ['-c', 'command -v "$1"', 'resolve', tool])
    ).stdout.trim();
    await symlink(location, path.join(real, tool));
    if (tool === options.missing) {
      continue;
    }
    if (mocked.has(tool)) {
      await writeFile(path.join(mocks, tool), mock, { mode: 0o700 });
    } else {
      await symlink(location, path.join(mocks, tool));
    }
  }
  if (options.privilege) {
    await writeFile(path.join(mocks, options.privilege), mock, { mode: 0o700 });
  }
  const manifest = path.join(directory, 'checksums');
  const binary = path.join(directory, 'payload');
  await writeFile(binary, payload, { mode: 0o600 });
  await writeFile(manifest, options.manifest ?? `${digest}  piped-amd64\n${digest}  piped-arm64\n`);
  const data = path.join(directory, 'data');
  const env = {
    PATH: mocks,
    TMPDIR: temporary,
    PIPED_INSTALL_TEST_REAL: real,
    PIPED_INSTALL_TEST_CALLS: path.join(directory, 'calls'),
    PIPED_INSTALL_TEST_MANIFEST: manifest,
    PIPED_INSTALL_TEST_PAYLOAD: binary,
    PIPED_INSTALL_TEST_TARGET: path.join(bin, 'piped'),
    PIPED_INSTALL_TEST_LINK: path.join(links, 'piped'),
    PIPED_INSTALL_TEST_DATA: data,
    ...options.env,
  };
  return {
    directory,
    mocks,
    bin,
    links,
    data,
    binary,
    manifest,
    env,
    temporary,
    invoke: (args = []) =>
      run(
        '/bin/sh',
        [
          installer,
          '--bin-directory',
          bin,
          '--link-directory',
          links,
          '--data-directory',
          data,
          ...args,
        ],
        {
          env,
        },
      ),
  };
}

async function noPartialInstallation(f) {
  expect(await readdir(f.temporary)).toEqual([]);
  expect((await readdir(f.bin)).filter((name) => name.startsWith('.piped-install.'))).toEqual([]);
  await expect(stat(path.join(f.bin, 'piped'))).rejects.toMatchObject({ code: 'ENOENT' });
  await expect(readlink(path.join(f.links, 'piped'))).rejects.toMatchObject({ code: 'ENOENT' });
}

test.each(['x86_64', 'amd64', 'aarch64', 'arm64'])(
  'installs and verifies %s without executing it',
  async (architecture) => {
    const f = await fixture({ env: { PIPED_INSTALL_TEST_ARCH: architecture } });
    const result = await f.invoke();
    expect(result.stdout).toContain('Installed v1.1.1');
    expect(await readFile(path.join(f.bin, 'piped'), 'utf8')).toBe(payload);
    expect(await readlink(path.join(f.links, 'piped'))).toBe(path.join(f.bin, 'piped'));
    expect(await readFile(path.join(f.links, 'piped'), 'utf8')).toBe(payload);
    expect((await stat(path.join(f.bin, 'piped'))).mode & 0o777).toBe(0o755);
    expect((await stat(f.data)).mode & 0o777).toBe(0o700);
    expect(await stat(path.join(f.bin, 'piped'))).toMatchObject({
      uid: process.getuid(),
      gid: process.getgid(),
    });
    expect(await stat(f.bin)).toMatchObject({ uid: process.getuid(), gid: process.getgid() });
    expect(await readdir(f.data)).toEqual([]);
    expect(await readdir(f.temporary)).toEqual([]);
    const calls = await readFile(f.env.PIPED_INSTALL_TEST_CALLS, 'utf8');
    expect(calls).toContain('/v1.1.1/SHA256SUMS');
    expect(calls).toContain(
      '/v1.1.1/piped-' +
        (architecture === 'arm64' || architecture === 'aarch64' ? 'arm64' : 'amd64'),
    );
    expect(calls).toContain('sha256sum -c -');
    expect(calls).toContain('chmod 755');
    expect(calls).toContain(`chown ${process.getuid()}:${process.getgid()} ${f.bin}\n`);
    expect(calls).toMatch(
      new RegExp(`chown ${process.getuid()}:${process.getgid()} .*\\.piped-install\\.`),
    );
    expect(calls.indexOf('sha256sum -c -')).toBeLessThan(calls.indexOf('cp '));
    expect(calls.lastIndexOf('sha256sum ')).toBeLessThan(calls.indexOf('chmod 755'));
    expect(result.stderr).not.toContain('must not run');
  },
);

test('an explicit release stays on the official origin and existing data stays untouched', async () => {
  const f = await fixture();
  await mkdir(f.data, { mode: 0o700 });
  await writeFile(path.join(f.data, '.env'), 'synthetic existing configuration', { mode: 0o600 });
  await f.invoke(['--version', 'v1.2.3-beta.2']);
  expect(await readFile(path.join(f.data, '.env'), 'utf8')).toBe(
    'synthetic existing configuration',
  );
  expect((await stat(f.data)).mode & 0o777).toBe(0o700);
  const calls = await readFile(f.env.PIPED_INSTALL_TEST_CALLS, 'utf8');
  expect(calls).toContain(
    'https://github.com/dj0rdj3/piped/releases/download/v1.2.3-beta.2/piped-amd64',
  );
  expect(
    calls
      .split('\n')
      .filter((call) => call.startsWith('chown '))
      .some((call) => call.endsWith(' ' + f.data)),
  ).toBe(false);
  expect(calls).toContain(`chown ${process.getuid()}:${process.getgid()} ${f.bin}\n`);
});

test.each([
  ['unsupported OS', { env: { PIPED_INSTALL_TEST_OS: 'Darwin' } }, []],
  ['unsupported architecture', { env: { PIPED_INSTALL_TEST_ARCH: 'riscv64' } }, []],
  ['missing checksum tool', { missing: 'sha256sum' }, []],
  ['unknown option', {}, ['--remote-url', 'https://untrusted.invalid']],
  ['missing option value', {}, ['--version']],
  ['unsafe version', {}, ['--version', '../../another']],
  ['oversized version', {}, ['--version', 'v' + '1'.repeat(128)]],
  ['relative path', {}, ['--bin-directory', 'relative']],
  ['relative command path', {}, ['--link-directory', 'relative']],
  ['overlapping command path', {}, (f) => ['--link-directory', f.bin]],
  ['trailing slash', {}, ['--bin-directory', '/tmp/']],
  ['traversal', {}, ['--data-directory', '/tmp/../etc']],
  ['backslash', {}, ['--data-directory', '/tmp/a\\b']],
  ['control character', {}, (f) => ['--data-directory', path.join(f.directory, 'data\nbad')]],
  ['manifest HTTP failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'manifest-download' } }, []],
  ['binary HTTP failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'binary-download' } }, []],
  ['missing selected checksum', { manifest: `${digest}  unrelated\n` }, []],
  ['duplicate checksum', { manifest: `${digest}  piped-amd64\n${digest}  piped-amd64\n` }, []],
  ['short checksum', { manifest: 'ab  piped-amd64\n' }, []],
  ['nonhex checksum', { manifest: `${'z'.repeat(64)}  piped-amd64\n` }, []],
  ['extra checksum fields', { manifest: `${digest}  piped-amd64 extra\n` }, []],
  ['wrong checksum', { manifest: `${'0'.repeat(64)}  piped-amd64\n` }, []],
  ['copy failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'copy' } }, []],
  ['copy changed after verification', { env: { PIPED_INSTALL_TEST_FAILURE: 'tampered-copy' } }, []],
  ['executable ownership failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'chown' } }, []],
  ['data ownership failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'data-owner' } }, []],
  ['directory ownership failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'directory-owner' } }, []],
  ['directory mode failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'directory-mode' } }, []],
  ['command symlink failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'command-link' } }, []],
  ['temporary-directory failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'temporary' } }, []],
  ['staging-file failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'stage' } }, []],
  ['executable-permission failure', { env: { PIPED_INSTALL_TEST_FAILURE: 'chmod' } }, []],
])('refuses %s and cleans its temporary files', async (_name, options, args) => {
  const f = await fixture(options);
  await expect(f.invoke(typeof args === 'function' ? args(f) : args)).rejects.toThrow();
  await noPartialInstallation(f);
});

test.each(['file', 'symlink'])('does not replace an existing executable %s', async (kind) => {
  const f = await fixture();
  const destination = path.join(f.bin, 'piped');
  if (kind === 'file') {
    await writeFile(destination, 'keep existing executable');
  } else {
    await symlink(f.binary, destination);
  }
  await expect(f.invoke()).rejects.toThrow(/Executable already exists/);
  expect(await readFile(destination, 'utf8')).toBe(
    kind === 'file' ? 'keep existing executable' : payload,
  );
  await expect(readFile(f.env.PIPED_INSTALL_TEST_CALLS, 'utf8')).resolves.not.toContain('curl ');
});

test('refuses a dangling executable symlink before downloading', async () => {
  const f = await fixture();
  const destination = path.join(f.bin, 'piped');
  const missing = path.join(f.directory, 'missing-binary');
  await symlink(missing, destination);
  await expect(f.invoke()).rejects.toThrow(/Executable already exists/);
  expect(await readlink(destination)).toBe(missing);
  await expect(readFile(f.env.PIPED_INSTALL_TEST_CALLS, 'utf8')).resolves.not.toContain('curl ');
});

test("a publication race preserves the competing file and removes this operation's empty data directory", async () => {
  const f = await fixture({ env: { PIPED_INSTALL_TEST_FAILURE: 'publish-race' } });
  await expect(f.invoke()).rejects.toThrow();
  expect(await readFile(path.join(f.bin, 'piped'), 'utf8')).toBe('another installation\n');
  expect(await readdir(f.bin)).toEqual(['piped']);
  await expect(stat(f.data)).rejects.toMatchObject({ code: 'ENOENT' });
});

test.each(['directory', 'symlink'])(
  'a competing %s cannot redirect final publication',
  async (kind) => {
    const f = await fixture({ env: { PIPED_INSTALL_TEST_FAILURE: `publish-${kind}-race` } });
    f.env.PIPED_INSTALL_TEST_OUTSIDE = path.join(f.directory, 'outside');
    await expect(f.invoke()).rejects.toThrow();
    expect(await readdir(path.join(f.bin, 'piped'))).toEqual([]);
    expect(await readdir(f.bin)).toEqual(['piped']);
    await expect(stat(f.data)).rejects.toMatchObject({ code: 'ENOENT' });
  },
);

test.each(['bin', 'data', 'links'])('refuses a symlinked %s directory', async (selected) => {
  const f = await fixture();
  const target = path.join(f.directory, 'outside');
  await mkdir(target);
  const name = selected === 'bin' ? f.bin : selected === 'links' ? f.links : f.data;
  if (selected !== 'data') {
    await rm(name, { recursive: true });
  }
  await symlink(target, name);
  await expect(f.invoke()).rejects.toThrow(/symlinks/);
  expect(await readdir(target)).toEqual([]);
});

test('refuses a data file without overwriting it', async () => {
  const f = await fixture();
  await writeFile(f.data, 'keep this file');
  await expect(f.invoke()).rejects.toThrow(/data path is not a directory/);
  expect(await readFile(f.data, 'utf8')).toBe('keep this file');
  await noPartialInstallation(f);
});

test.each([
  ['manifest', 1048577],
  ['binary', 268435457],
])('rejects an oversized %s before publication', async (kind, bytes) => {
  const f = await fixture();
  const file = await open(kind === 'manifest' ? f.manifest : f.binary, 'w');
  await file.truncate(bytes);
  await file.close();
  await expect(f.invoke()).rejects.toThrow(/too large/);
  await noPartialInstallation(f);
});

test.each(['sudo', 'doas', 'none'])('handles %s privilege availability', async (privilege) => {
  const f = await fixture({
    privilege: privilege === 'none' ? undefined : privilege,
    env: { PIPED_INSTALL_TEST_CALLER: 'unprivileged' },
  });
  await rm(f.bin, { recursive: true });
  if (privilege === 'none') {
    await expect(f.invoke()).rejects.toThrow(/needs root, sudo, or doas/);
  } else {
    await f.invoke();
    expect(await readFile(path.join(f.bin, 'piped'), 'utf8')).toBe(payload);
    expect((await stat(f.bin)).mode & 0o777).toBe(0o755);
    expect(await readFile(f.env.PIPED_INSTALL_TEST_CALLS, 'utf8')).toContain(
      privilege + ' sh -s --',
    );
  }
});

test('help is available without downloads or privileges', async () => {
  const f = await fixture();
  const result = await f.invoke(['--help']);
  expect(result.stdout).toContain('Usage: sh install.sh');
  await expect(stat(f.env.PIPED_INSTALL_TEST_CALLS)).rejects.toMatchObject({ code: 'ENOENT' });
});

test('accepts uppercase release checksums', async () => {
  const f = await fixture({ manifest: `${digest.toUpperCase()}  piped-amd64\n` });
  await f.invoke();
  expect(await readFile(path.join(f.bin, 'piped'), 'utf8')).toBe(payload);
});

test('does not overwrite a regular file used as the executable directory', async () => {
  const f = await fixture();
  await rm(f.bin, { recursive: true });
  await writeFile(f.bin, 'keep this file');
  await expect(f.invoke()).rejects.toThrow(/executable path is not a directory/);
  expect(await readFile(f.bin, 'utf8')).toBe('keep this file');
  expect(await readdir(f.temporary)).toEqual([]);
});

test('a directory creation race cannot redirect privileged publication', async () => {
  async function racedFixture() {
    const f = await fixture({ env: { PIPED_INSTALL_TEST_CALLER: 'root' } });
    await rm(f.bin, { recursive: true });
    f.env.PIPED_INSTALL_TEST_RACE_PARENT = f.directory;
    f.env.PIPED_INSTALL_TEST_RACE_DIRECTORY = f.bin;
    return f;
  }
  const f = await racedFixture();
  await expect(f.invoke()).rejects.toThrow();
  expect(await readdir(f.bin)).toEqual(['keep']);
  expect(await readFile(path.join(f.bin, 'keep'), 'utf8')).toBe('competing directory\n');
  expect(await readdir(f.temporary)).toEqual([]);
  const faulty = await racedFixture();
  const source = await readFile(installer, 'utf8');
  const exclusive = 'mkdir -m 755 "$bin_directory"';
  expect(source).toContain(exclusive);
  const mutant = path.join(faulty.directory, 'mutant.sh');
  await writeFile(mutant, source.replace(exclusive, 'mkdir -p -m 755 "$bin_directory"'));
  await expect(
    run(
      '/bin/sh',
      [
        mutant,
        '--bin-directory',
        faulty.bin,
        '--link-directory',
        faulty.links,
        '--data-directory',
        faulty.data,
      ],
      {
        env: faulty.env,
      },
    ),
  ).rejects.toThrow(/dedicated to Piped and empty/);
  await expect(stat(path.join(faulty.bin, 'piped'))).rejects.toMatchObject({ code: 'ENOENT' });
  expect(await readFile(path.join(faulty.bin, 'keep'), 'utf8')).toBe('competing directory\n');
});

test.each(['symlink', 'writable', 'owner'])(
  'refuses an unsafe privileged ancestor: %s',
  async (kind) => {
    const f = await fixture({ env: { PIPED_INSTALL_TEST_CALLER: 'root' } });
    const parent = path.join(f.directory, 'unsafe');
    const outside = path.join(f.directory, 'outside');
    await mkdir(outside, { mode: 0o700 });
    if (kind === 'symlink') {
      await symlink(outside, parent);
    } else {
      await mkdir(parent, { mode: 0o700 });
      if (kind === 'writable') {
        await chmod(parent, 0o777);
      } else {
        f.env.PIPED_INSTALL_TEST_UNSAFE_OWNER = parent;
      }
    }
    await expect(f.invoke(['--bin-directory', path.join(parent, 'bin')])).rejects.toThrow(
      /privileged/,
    );
    expect(await readdir(outside)).toEqual([]);
    if (kind !== 'symlink') {
      expect(await readdir(parent)).toEqual([]);
    }
    expect(await readdir(f.temporary)).toEqual([]);
  },
);

test('the control-character regression rejects a deliberately weakened installer', async () => {
  const f = await fixture();
  const source = await readFile(installer, 'utf8');
  const guard =
    'if [ "$directory" != "$(printf \'%s\' "$directory" | LC_ALL=C tr -d \'\\000-\\037\\177\')" ]; then';
  expect(source).toContain(guard);
  const mutant = path.join(f.directory, 'mutant.sh');
  await writeFile(mutant, source.replace(guard, 'if false; then'));
  const args = [
    '--bin-directory',
    f.bin,
    '--link-directory',
    f.links,
    '--data-directory',
    path.join(f.directory, 'data\nbad'),
  ];
  async function rejectControlPath(script) {
    await expect(run('/bin/sh', [script, ...args], { env: f.env })).rejects.toThrow(
      /control characters/,
    );
  }
  await rejectControlPath(installer);
  await expect(rejectControlPath(mutant)).rejects.toThrow();
  expect(await readFile(path.join(f.bin, 'piped'), 'utf8')).toBe(payload);
  expect(await stat(path.join(f.directory, 'data\nbad'))).toMatchObject({ uid: process.getuid() });
});

test('a truncated streamed installer cannot publish files', async () => {
  const f = await fixture();
  const source = await readFile(installer, 'utf8');
  const truncated = source.slice(0, source.lastIndexOf('\n}'));
  const script = path.join(f.directory, 'truncated.sh');
  await writeFile(script, truncated);
  await expect(
    run(
      '/bin/sh',
      [
        '-c',
        'cat "$1" | sh -s -- --bin-directory "$2" --data-directory "$3" --link-directory "$4"',
        'stream',
        script,
        f.bin,
        f.data,
        f.links,
      ],
      { env: f.env, timeout: 5000 },
    ),
  ).rejects.toThrow();
  await noPartialInstallation(f);
});

test.each(['shared executable', 'hidden file', 'dangling symlink'])(
  'refuses ownership of an occupied installation directory: %s',
  async (scenario) => {
    const f = await fixture();
    const name = path.join(f.bin, scenario === 'hidden file' ? '.keep' : 'keep');
    if (scenario === 'dangling symlink') {
      await symlink(path.join(f.directory, 'missing'), name);
    } else {
      await writeFile(name, 'unrelated installation');
    }
    await expect(f.invoke()).rejects.toThrow(/dedicated to Piped and empty/);
    expect((await readdir(f.bin)).sort()).toEqual([path.basename(name)]);
    const calls = await readFile(f.env.PIPED_INSTALL_TEST_CALLS, 'utf8');
    expect(calls).not.toContain('chown ');
    await noPartialInstallation(f);
  },
);

test('privileged publication assigns the calling UID:GID to the executable and dedicated directory', async () => {
  const f = await fixture({
    privilege: 'sudo',
    env: { PIPED_INSTALL_TEST_CALLER: 'unprivileged' },
  });
  await rm(f.bin, { recursive: true });
  await f.invoke();
  const calls = await readFile(f.env.PIPED_INSTALL_TEST_CALLS, 'utf8');
  expect(calls).toContain('chown 10001:10001 ' + f.bin + '\n');
  expect(calls).toMatch(/chown 10001:10001 .*\.piped-install\./);
  expect(calls).toContain('chown 10001:10001 ' + f.data + '\n');
  expect((await stat(f.bin)).mode & 0o777).toBe(0o755);
  expect((await stat(path.join(f.bin, 'piped'))).mode & 0o777).toBe(0o755);
});

test.each(['copy', 'data-owner', 'directory-owner', 'directory-mode', 'command-link'])(
  'failed privileged creation removes only its own empty directories: %s',
  async (failure) => {
    const f = await fixture({
      env: { PIPED_INSTALL_TEST_CALLER: 'root', PIPED_INSTALL_TEST_FAILURE: failure },
    });
    await rm(f.bin, { recursive: true });
    await expect(f.invoke()).rejects.toThrow();
    await expect(stat(f.bin)).rejects.toMatchObject({ code: 'ENOENT' });
    await expect(stat(f.data)).rejects.toMatchObject({ code: 'ENOENT' });
    expect(await readdir(f.temporary)).toEqual([]);
  },
);

test.each(['file', 'symlink', 'dangling symlink', 'directory'])(
  'preserves an existing command destination: %s',
  async (kind) => {
    const f = await fixture();
    const command = path.join(f.links, 'piped');
    if (kind === 'file') {
      await writeFile(command, 'existing command');
    } else if (kind === 'directory') {
      await mkdir(command);
    } else {
      await symlink(kind === 'symlink' ? f.binary : path.join(f.directory, 'missing'), command);
    }
    await expect(f.invoke()).rejects.toThrow(/Command path already exists/);
    expect(await readdir(f.links)).toEqual(['piped']);
    expect(await readdir(f.bin)).toEqual([]);
    await expect(readFile(f.env.PIPED_INSTALL_TEST_CALLS, 'utf8')).resolves.not.toContain('curl ');
  },
);

test('a command publication race preserves the competing command and rolls back this installation', async () => {
  const f = await fixture({ env: { PIPED_INSTALL_TEST_FAILURE: 'command-link-race' } });
  await expect(f.invoke()).rejects.toThrow();
  expect(await readFile(path.join(f.links, 'piped'), 'utf8')).toBe('another command\n');
  expect(await readdir(f.bin)).toEqual([]);
  await expect(stat(f.data)).rejects.toMatchObject({ code: 'ENOENT' });
  expect(await readdir(f.temporary)).toEqual([]);
});

test('a missing command directory is refused without leaving a partial installation', async () => {
  const f = await fixture();
  await rm(f.links, { recursive: true });
  await expect(f.invoke()).rejects.toThrow(/command symlink directory must already exist/);
  await noPartialInstallation(f);
});

test('a completed command publication survives a lost success acknowledgement', async () => {
  const f = await fixture({ env: { PIPED_INSTALL_TEST_FAILURE: 'command-link-committed' } });
  await expect(f.invoke()).rejects.toThrow();
  expect(await readFile(path.join(f.links, 'piped'), 'utf8')).toBe(payload);
  expect(await readlink(path.join(f.links, 'piped'))).toBe(path.join(f.bin, 'piped'));
  expect(await readdir(f.bin)).toEqual(['piped']);
  expect(await readdir(f.data)).toEqual([]);
  expect(await readdir(f.temporary)).toEqual([]);
});
