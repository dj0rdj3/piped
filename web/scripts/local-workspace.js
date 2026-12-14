import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { constants } from 'node:fs';
import {
  copyFile,
  lstat,
  mkdir,
  mkdtemp,
  readFile,
  readdir,
  rename,
  rm,
  symlink,
  writeFile,
} from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';

const publicRoots = [
  '.github',
  'bundled-plugins',
  'cmd',
  'docs',
  'internal',
  'pluginapi',
  'scripts',
  'tests',
  'web',
];
const publicFiles = [
  '.dockerignore',
  '.env.example',
  '.gitattributes',
  '.gitignore',
  'AGENTS.md',
  'API.md',
  'DEV.md',
  'Dockerfile',
  'LICENSE',
  'Makefile',
  'README.md',
  'REQUIREMENTS.md',
  'SECURITY.md',
  'compose.yaml',
  'go.mod',
  'go.sum',
  'install.sh',
  'release.bake.hcl',
];

export const hash = (data) => createHash('sha256').update(data).digest('hex');

export async function publicSource(root) {
  const inputs = new Map();
  let paths;
  try {
    await lstat(path.join(root, '.git'));
    paths = git(root, ['ls-files', '--cached', '--others', '--exclude-standard', '-z'], true)
      .split('\0')
      .filter(
        (name) =>
          name &&
          (publicFiles.includes(name) ||
            publicRoots.some((directory) => name.startsWith(directory + '/'))),
      );
  } catch (error) {
    if (error.code !== 'ENOENT') {
      throw error;
    }
    paths = [...publicFiles, ...publicRoots];
  }
  const visit = async (relative) => {
    assert.ok(
      !path.isAbsolute(relative) && !relative.split(path.sep).includes('..'),
      'Unsafe public source path.',
    );
    if (
      relative
        .split(path.sep)
        .some(
          (name) =>
            ['node_modules', '.cache', '.tools', '.git', 'dist', 'dist-site'].includes(name) ||
            name.startsWith('.tooling-check-') ||
            (name.startsWith('.env') && relative !== '.env.example') ||
            /\.db(?:-shm|-wal)?$/.test(name),
        )
    ) {
      return;
    }
    let info;
    try {
      info = await lstat(path.join(root, relative));
    } catch (error) {
      if (error.code === 'ENOENT') {
        return;
      }
      throw error;
    }
    if (info.isDirectory()) {
      for (const entry of (await readdir(path.join(root, relative))).sort()) {
        await visit(path.join(relative, entry));
      }
    } else {
      assert.ok(info.isFile(), `Public source must be a regular file: ${relative}`);
      const data = await readFile(path.join(root, relative));
      inputs.set(relative, {
        path: relative,
        data,
        mode: info.mode & 0o111 ? 0o755 : 0o644,
        digest: hash(data),
      });
    }
  };
  for (const name of paths.sort()) {
    await visit(name);
  }
  const files = [...inputs.keys()].sort().map((name) => inputs.get(name));
  return {
    files,
    digest: hash(JSON.stringify(files.map((file) => [file.path, file.mode, file.digest]))),
  };
}

export function git(root, args, raw = false) {
  const env = {
    ...process.env,
    GIT_CONFIG_GLOBAL: os.devNull,
    GIT_CONFIG_NOSYSTEM: '1',
    GIT_TERMINAL_PROMPT: '0',
  };
  for (const key of [
    'GIT_DIR',
    'GIT_WORK_TREE',
    'GIT_INDEX_FILE',
    'GIT_OBJECT_DIRECTORY',
    'GIT_ALTERNATE_OBJECT_DIRECTORIES',
  ]) {
    delete env[key];
  }
  const result = spawnSync(
    'git',
    [
      '-c',
      'core.hooksPath=/dev/null',
      '-c',
      'core.fsmonitor=false',
      '-c',
      'core.untrackedCache=false',
      '-c',
      'core.autocrlf=false',
      '-c',
      'commit.gpgsign=false',
      ...args,
    ],
    { cwd: root, env, encoding: 'utf8', timeout: 30000, maxBuffer: 1024 * 1024 },
  );
  assert.equal(result.status, 0, result.stderr || String(result.error));
  return raw ? result.stdout : result.stdout.trim();
}

async function privateDirectory(directory) {
  await mkdir(directory, { mode: 0o700, recursive: true });
  const info = await lstat(directory);
  assert.ok(
    info.isDirectory() && info.uid === process.getuid() && (info.mode & 0o077) === 0,
    'Local workspace must be a private, owned directory.',
  );
}

export async function acquireWorkspace(root) {
  const base = path.join(os.tmpdir(), `piped-local-${process.getuid()}-${hash(root).slice(0, 16)}`);
  await privateDirectory(base);
  const active = path.join(base, 'active');
  try {
    await mkdir(active, { mode: 0o700 });
  } catch (error) {
    if (error.code === 'EEXIST') {
      throw new Error(
        `A local workspace already exists at ${active}. Check its owner and remaining workers before removing it.`,
        { cause: error },
      );
    }
    throw error;
  }
  try {
    await writeFile(path.join(active, 'owner.json'), JSON.stringify({ root, pid: process.pid }), {
      flag: 'wx',
      mode: 0o600,
    });
  } catch (error) {
    await rm(active, { recursive: true });
    throw error;
  }
  return active;
}

export async function linkRuntime(root, destination) {
  try {
    await symlink(path.join(root, '.tools'), path.join(destination, '.tools'), 'dir');
  } catch (error) {
    if (error.code !== 'EEXIST') {
      throw error;
    }
  }
  await mkdir(path.join(destination, '.cache'), { recursive: true });
  for (const name of ['go-build', 'go', 'npm']) {
    await mkdir(path.join(root, '.cache', name), { recursive: true });
    await symlink(path.join(root, '.cache', name), path.join(destination, '.cache', name), 'dir');
  }
  const dependencies = path.join(root, 'web/node_modules');
  const modules = path.join(destination, 'web/node_modules');
  await mkdir(modules, { recursive: true });
  for (const name of await readdir(dependencies)) {
    if (['.vite', '.vite-temp', '.cache'].includes(name)) {
      continue;
    }
    await symlink(path.join(dependencies, name), path.join(modules, name));
  }
}

export async function createSource(root, destination, source) {
  await mkdir(destination, { mode: 0o700 });
  for (const file of source.files) {
    const target = path.join(destination, file.path);
    await mkdir(path.dirname(target), { recursive: true });
    await writeFile(target, file.data, { flag: 'wx', mode: file.mode });
  }
  git(destination, ['init', '--initial-branch=main', '--template=']);
  git(destination, ['add', '--all', '--force']);
  git(destination, [
    '-c',
    'user.name=Local verification',
    '-c',
    'user.email=local@example.invalid',
    'commit',
    '-qm',
    'local source snapshot',
  ]);
  await linkRuntime(root, destination);
  return git(destination, ['rev-parse', 'HEAD']);
}

export async function cloneSource(root, source, destination) {
  git(path.dirname(destination), [
    'clone',
    '--shared',
    '--no-hardlinks',
    '--quiet',
    source,
    destination,
  ]);
  await linkRuntime(root, destination);
}

export async function copyTree(source, destination) {
  const info = await lstat(source);
  assert.ok(info.isDirectory(), 'Artifact directory cannot be a symlink.');
  await mkdir(destination, { recursive: true });
  assert.ok((await lstat(destination)).isDirectory(), 'Artifact destination cannot be a symlink.');
  for (const name of await readdir(source)) {
    const input = path.join(source, name);
    const output = path.join(destination, name);
    const entry = await lstat(input);
    if (entry.isDirectory()) {
      await copyTree(input, output);
    } else {
      assert.ok(entry.isFile(), 'Artifact must be a regular file.');
      await copyFile(input, output, constants.COPYFILE_EXCL);
    }
  }
}

export async function replaceTree(source, destination) {
  await mkdir(path.dirname(destination), { recursive: true });
  const staging = await mkdtemp(`${destination}.local-new-`);
  let previous;
  let retained = false;
  let promoted = false;
  try {
    previous = await mkdtemp(`${destination}.local-old-`);
    await copyTree(source, staging);
    try {
      assert.ok((await lstat(destination)).isDirectory(), 'Output directory cannot be a symlink.');
      await rename(destination, previous);
      retained = true;
    } catch (error) {
      if (error.code !== 'ENOENT') {
        throw error;
      }
    }
    try {
      await rename(staging, destination);
      promoted = true;
    } catch (error) {
      if (retained) {
        await rename(previous, destination);
        retained = false;
      }
      throw error;
    }
  } finally {
    await rm(staging, { recursive: true, force: true });
    if (previous && (promoted || !retained)) {
      await rm(previous, { recursive: true, force: true });
    }
  }
}

export async function replaceBinary(source, destination, digest) {
  const info = await lstat(source);
  assert.ok(info.isFile() && info.mode & 0o111, 'Build output must be a regular executable.');
  await replaceFile(source, destination, digest);
}

export async function replaceFile(source, destination, digest) {
  const info = await lstat(source);
  assert.ok(
    info.isFile() && info.size > 0 && info.size <= 256 * 1024 ** 2,
    'Output must be a bounded regular file.',
  );
  await mkdir(path.dirname(destination), { recursive: true });
  assert.ok(
    (await lstat(path.dirname(destination))).isDirectory(),
    'Output parent cannot be a symlink.',
  );
  const staging = await mkdtemp(path.join(path.dirname(destination), '.local-file-'));
  try {
    const pending = path.join(staging, 'binary');
    await copyFile(source, pending, constants.COPYFILE_EXCL);
    assert.equal(hash(await readFile(pending)), digest, 'Output changed after verification.');
    await rename(pending, destination);
  } finally {
    await rm(staging, { recursive: true });
  }
}
