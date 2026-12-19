import { readFile, readdir, mkdtemp, rm, writeFile, mkdir, stat } from 'node:fs/promises';
import { execFile } from 'node:child_process';
import process, { execPath } from 'node:process';
import { promisify } from 'node:util';
import { get } from 'node:http';
import { createHash } from 'node:crypto';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import { expect, test, onTestFinished } from 'vitest';
import siteConfig from '../../site.vite.config.js';
import { createServer } from 'vite';

const webRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const siteRoot = path.join(webRoot, 'site');
const siteURL = 'https://dj0rdj3.github.io/piped/';
const pages = [
  'index.html',
  '404.html',
  'docs/index.html',
  'docs/hosts/index.html',
  'docs/jobs/index.html',
  'docs/configuration/index.html',
  'docs/maintenance/index.html',
  'docs/api/index.html',
  'docs/plugins/index.html',
  'docs/official-plugins/index.html',
  'docs/official-plugins/proxmox/index.html',
];

async function readDocument(filename) {
  const html = await readFile(filename, 'utf8');
  return new window.DOMParser().parseFromString(html, 'text/html');
}

function normalizedText(element) {
  return element.textContent.replace(/\s+/g, ' ').trim();
}

function httpGet(url) {
  return new Promise((resolve, reject) => {
    const request = get(url, (response) => {
      let body = '';
      response.setEncoding('utf8');
      response.on('data', (chunk) => {
        body += chunk;
      });
      response.on('end', () => resolve({ status: response.statusCode, body }));
      response.on('error', reject);
    });
    request.on('error', reject);
    request.setTimeout(10000, () => request.destroy(new Error('Site HTTP check timed out')));
  });
}

test('the live server serves website assets and rejects private files outside the site', async () => {
  const fixture = await mkdtemp(path.join(webRoot, '.tooling-check-site-security-'));
  const probe = path.join(fixture, 'private.db');
  const siteServer = await createServer({
    ...siteConfig,
    configFile: false,
    logLevel: 'silent',
    server: { ...siteConfig.server, port: 0 },
    optimizeDeps: { noDiscovery: true, include: [] },
  });
  try {
    await writeFile(probe, 'private-data-regression-marker');
    await siteServer.listen();
    const address = siteServer.httpServer.address();
    const origin = `http://127.0.0.1:${address.port}`;
    const homepage = await httpGet(origin + '/piped/');
    expect(homepage.status).toBe(200);
    const homepageDocument = new window.DOMParser().parseFromString(homepage.body, 'text/html');
    expect(homepageDocument.title).toMatch(/^Piped\b/);
    expect(homepageDocument.querySelector('link[rel="canonical"]').href).toBe(siteURL);
    expect(homepage.body).toContain("style-src 'self' 'unsafe-inline'");
    const stylesheet = await httpGet(origin + '/piped/style.css');
    expect(stylesheet.status).toBe(200);
    expect(stylesheet.body).toContain('#b5e543');
    const script = await httpGet(origin + '/piped/copy.js');
    expect(script.status).toBe(200);
    expect(script.body).toContain('initializeCopyButtons');
    const forbidden = await httpGet(origin + '/piped/@fs' + probe);
    expect(forbidden.status).toBe(403);
    expect(forbidden.body).not.toContain('private-data-regression-marker');
  } finally {
    await siteServer.close();
    await rm(fixture, { recursive: true, force: true });
  }
}, 30000);

test('live preview remains loopback-only and its relaxed policy is restricted to serving', async () => {
  expect(siteConfig.server.host).toBe('127.0.0.1');
  expect(siteConfig.server.port).toBe(5174);
  expect(siteConfig.server.strictPort).toBe(true);
  expect(siteConfig.server.fs.allow).toEqual([siteRoot]);
  expect(siteConfig.preview.host).toBe('127.0.0.1');
  expect(siteConfig.build.outDir).toBe('../dist-site');
  expect(siteConfig.build.modulePreload.polyfill).toBe(false);
  const plugin = siteConfig.plugins.find((plugin) => plugin.name === 'local-site-preview-policy');
  expect(plugin.apply).toBe('serve');
  const original = await readFile(path.join(siteRoot, 'index.html'), 'utf8');
  const preview = plugin.transformIndexHtml(original);
  expect(preview).toContain("style-src 'self' 'unsafe-inline';");
  expect(preview).toContain("connect-src 'self' ws://127.0.0.1:5174;");
  expect(preview).toContain("script-src 'self';");
  expect(original).not.toContain('unsafe-inline');
});

test('GitHub publication deploys main updates, retains manual control and uploads only the isolated website', async () => {
  const workflow = await readFile(path.join(webRoot, '../.github/workflows/pages.yml'), 'utf8');
  expect(workflow).toMatch(/on:\s+push:\s+branches: \[main\]\s+workflow_dispatch:/);
  expect(workflow).not.toMatch(/^\s*(pull_request|schedule|workflow_run):/m);
  expect(workflow).toMatch(/deploy:\s+description:.*\n\s+type: boolean\n\s+default: false/);
  expect(workflow).toContain("if: ${{ github.event_name == 'push' || inputs.deploy }}");
  expect(workflow).toContain('path: web/dist-site');
  expect(workflow).toContain('persist-credentials: false');
  expect(workflow).toContain('needs: build');
  expect(workflow).toMatch(/permissions:\s+contents: read/);
  expect(workflow.split(/^ {2}deploy:\n/m)[1]).toContain('pages: write');
  expect(workflow.split('  build:')[1].split('  deploy:')[0]).not.toContain('pages: write');
  for (const action of workflow.matchAll(/uses: (.+)/g)) {
    expect(action[1]).toMatch(/^actions\/[a-z-]+@[a-f0-9]{40} # v/);
  }
  const dockerIgnore = await readFile(path.join(webRoot, '../.dockerignore'), 'utf8');
  for (const excluded of ['web/site/', 'web/site.vite.config.js', 'web/dist-site/']) {
    expect(dockerIgnore.split('\n')).toContain(excluded);
  }
});

test('clean removes generated artifacts while preserving website sources, data, secrets, and caches', async (t) => {
  const fixture = await mkdtemp(path.join(webRoot, '.tooling-check-site-clean-'));
  t.onTestFinished(() => rm(fixture, { recursive: true, force: true }));
  const artifacts = ['bin/piped', 'web/dist/index.html', 'web/dist-site/index.html'];
  const retained = ['web/site/index.html', '.env', 'data/piped.db', '.cache/build-marker'];
  for (const filename of [...artifacts, ...retained]) {
    await mkdir(path.dirname(path.join(fixture, filename)), { recursive: true });
    await writeFile(path.join(fixture, filename), 'fixture-only');
  }
  await promisify(execFile)('make', ['--file', path.join(webRoot, '../Makefile'), 'clean'], {
    cwd: fixture,
  });
  for (const filename of artifacts) {
    await expect(readFile(path.join(fixture, filename))).rejects.toMatchObject({ code: 'ENOENT' });
  }
  for (const filename of retained) {
    expect(await readFile(path.join(fixture, filename), 'utf8')).toBe('fixture-only');
  }
});

test('source installations use the system binary path and allow an environment override', async (t) => {
  const fixture = await mkdtemp(path.join(webRoot, '.tooling-check-install-'));
  t.onTestFinished(() => rm(fixture, { recursive: true, force: true }));
  const makefile = path.join(webRoot, '../Makefile');
  const args = ['--file', makefile, '--old-file=build', 'install'];
  const run = promisify(execFile);
  const defaultEnvironment = { ...process.env };
  delete defaultEnvironment.PIPED_BIN_PATH;
  delete defaultEnvironment.PIPED_LINK_PATH;
  const defaults = await run('make', [...args, '--dry-run'], {
    cwd: fixture,
    env: defaultEnvironment,
  });
  expect(defaults.stdout).toContain('install -m 755 bin/piped "${PIPED_BIN_PATH}"');
  const makeSource = await readFile(makefile, 'utf8');
  expect(makeSource).toContain('export PIPED_BIN_PATH ?= /usr/local/lib/piped/piped\n');
  await mkdir(path.join(fixture, 'bin'));
  const binary = path.join(fixture, 'bin/piped');
  const destination = path.join(fixture, 'custom directory', 'custom piped $(touch unexpected)');
  await writeFile(binary, '#!/bin/sh\nexit 0\n', { mode: 0o700 });
  const link = path.join(fixture, 'piped');
  const options = {
    cwd: fixture,
    env: { ...process.env, PIPED_BIN_PATH: destination, PIPED_LINK_PATH: link },
  };
  await run('make', args, options);
  expect(await readFile(destination, 'utf8')).toBe('#!/bin/sh\nexit 0\n');
  expect((await stat(destination)).mode & 0o777).toBe(0o755);
  expect(await readFile(link, 'utf8')).toBe('#!/bin/sh\nexit 0\n');
  expect((await run(link, [], options)).stdout).toBe('');
  await expect(stat(path.join(fixture, 'unexpected'))).rejects.toMatchObject({ code: 'ENOENT' });
  await rm(binary);
  await expect(run('make', args, options)).rejects.toThrow();
  expect(await readFile(destination, 'utf8')).toBe('#!/bin/sh\nexit 0\n');
});

test('local development explicitly selects the checkout configuration and respects overrides', async (t) => {
  const fixture = await mkdtemp(path.join(webRoot, '.tooling-check-dev-config-'));
  t.onTestFinished(() => rm(fixture, { recursive: true, force: true }));
  const tools = path.join(fixture, '.tools/bin');
  await mkdir(tools, { recursive: true });
  await writeFile(path.join(tools, 'go'), '#!/bin/sh\nprintf "%s\\n" "$PIPED_ENV_FILE"\n', {
    mode: 0o700,
  });
  const env = { ...process.env };
  delete env.PIPED_ENV_FILE;
  const args = ['--file', path.join(webRoot, '../Makefile'), '--old-file=frontend-dev', 'dev'];
  const run = promisify(execFile);
  const defaults = await run('make', args, { cwd: fixture, env });
  expect(defaults.stdout.split('\n')).toContain(path.join(fixture, '.env'));
  const custom = path.join(fixture, 'custom configuration.env');
  const overridden = await run('make', args, {
    cwd: fixture,
    env: { ...env, PIPED_ENV_FILE: custom },
  });
  expect(overridden.stdout.split('\n')).toContain(custom);
});

test('every public page is crawlable HTML with unique metadata, structured data, and accessible navigation', async () => {
  const titles = new Set();
  const descriptions = new Set();
  const sitemap = await readFile(path.join(siteRoot, 'public/sitemap.xml'), 'utf8');
  const sitemapDocument = new window.DOMParser().parseFromString(sitemap, 'application/xml');
  const indexedURLs = [...sitemapDocument.querySelectorAll('loc')].map((loc) => loc.textContent);
  expect(indexedURLs).toHaveLength(10);

  for (const page of pages) {
    const document = await readDocument(path.join(siteRoot, page));
    expect(document.documentElement.lang, page).toBe('en');
    expect(document.querySelector('meta[name="viewport"]').content, page).toContain(
      'width=device-width',
    );
    expect(document.querySelectorAll('h1'), page).toHaveLength(1);
    expect(document.querySelector('h1').textContent.trim(), page).not.toBe('');
    expect(document.querySelector('main#main'), page).not.toBeNull();
    expect(document.querySelector('footer').textContent, page).not.toContain('Your scripts.');
    expect(document.querySelector('a[href="#main"]').textContent.trim(), page).toBe(
      'Skip to content',
    );
    expect(document.querySelector('nav[aria-label="Main navigation"]'), page).not.toBeNull();
    expect(document.querySelector('nav[aria-label="Mobile navigation"]'), page).not.toBeNull();
    expect(document.querySelectorAll('input, select, textarea, form'), page).toHaveLength(0);
    const title = document.title;
    const description = document.querySelector('meta[name="description"]').content;
    expect(title.length, page).toBeGreaterThan(15);
    expect(description.length, page).toBeGreaterThan(60);
    expect(titles.has(title), page).toBe(false);
    expect(descriptions.has(description), page).toBe(false);
    titles.add(title);
    descriptions.add(description);
    const canonical = document.querySelector('link[rel="canonical"]').href;
    expect(canonical, page).toBe(siteURL + page.replace(/index\.html$/, ''));
    expect(document.querySelector('meta[property="og:url"]').content, page).toBe(canonical);
    expect(document.querySelector('meta[property="og:title"]').content, page).toBe(title);
    expect(document.querySelector('meta[property="og:description"]').content, page).toBe(
      description,
    );
    expect(document.querySelector('meta[name="twitter:card"]').content, page).toBe(
      'summary_large_image',
    );
    expect(document.querySelector('meta[property="og:image"]').content, page).toBe(
      siteURL + 'github-social-preview.jpg',
    );
    const schema = JSON.parse(
      document.querySelector('script[type="application/ld+json"]').textContent,
    );
    expect(schema.url, page).toBe(canonical);
    expect(schema.name, page).toBe(title);
    expect(schema).not.toHaveProperty('aggregateRating');
    if (page === '404.html') {
      expect(document.querySelector('meta[name="robots"]').content).toBe('noindex, follow');
      expect(indexedURLs).not.toContain(canonical);
    } else {
      expect(document.querySelector('meta[name="robots"]').content).toBe('index, follow');
      expect(indexedURLs).toContain(canonical);
    }
    if (page.startsWith('docs/')) {
      expect(document.querySelector('article > p.font-mono')).toBeNull();
      expect(document.querySelector('article a[href="/piped/docs/"]'), page).toBeNull();
      expect(
        document.querySelector('article a[href="https://github.com/dj0rdj3/piped"]'),
        page,
      ).toBeNull();
      expect(normalizedText(document.querySelector('aside')), page).not.toContain('View source');
      expect(document.querySelector('footer a[href="/piped/docs/"]'), page).not.toBeNull();
      expect(
        document.querySelector('footer a[href="https://github.com/dj0rdj3/piped"]'),
        page,
      ).not.toBeNull();
      expect(
        document.querySelectorAll('nav[aria-label="Documentation"] a[href^="/piped/docs/"]'),
      ).toHaveLength(9);
      expect(
        document.querySelectorAll('nav[aria-label="Documentation"] a[aria-current="page"]'),
      ).toHaveLength(1);
      expect(document.querySelectorAll('article section h2').length).toBeGreaterThanOrEqual(4);
      for (const link of document.querySelectorAll('nav[aria-label="On this page"] a')) {
        expect(link.classList.contains('aria-[current=location]:text-accent'), page).toBe(true);
        expect(link.hasAttribute('aria-current'), page).toBe(false);
      }
      const mobileNavigation = document.querySelector('nav[aria-label="Mobile documentation"]');
      const disclosure = mobileNavigation.closest('details');
      expect(disclosure.open, page).toBe(false);
      expect(disclosure.querySelector('summary').textContent.trim(), page).toBe(
        'Browse documentation',
      );
      expect(mobileNavigation.querySelectorAll('a[aria-current="page"]'), page).toHaveLength(1);
    }
  }
  const robots = await readFile(path.join(siteRoot, 'public/robots.txt'), 'utf8');
  expect(robots).toContain('Sitemap: ' + siteURL + 'sitemap.xml');
  expect(robots).not.toContain('Disallow: /');
  expect(await readFile(path.join(siteRoot, 'public/.nojekyll'), 'utf8')).toBe('');
});

test('all site routes share the branded social preview with accurate image metadata', async () => {
  const image = await readFile(path.join(siteRoot, 'public/github-social-preview.jpg'));
  expect(image).toEqual(await readFile(path.join(webRoot, '../docs/github-social-preview.jpg')));
  expect(image.byteLength).toBeLessThan(1_000_000);
  for (const page of [...pages, 'docs/deployment/index.html']) {
    const document = await readDocument(path.join(siteRoot, page));
    for (const selector of ['meta[property="og:image"]', 'meta[name="twitter:image"]']) {
      expect(document.querySelectorAll(selector), page).toHaveLength(1);
      expect(document.querySelector(selector).content, page).toBe(
        siteURL + 'github-social-preview.jpg',
      );
    }
    expect(document.querySelector('meta[property="og:image:type"]').content, page).toBe(
      'image/jpeg',
    );
    expect(document.querySelector('meta[property="og:image:width"]').content, page).toBe('1280');
    expect(document.querySelector('meta[property="og:image:height"]').content, page).toBe('640');
    for (const selector of ['meta[property="og:image:alt"]', 'meta[name="twitter:image:alt"]']) {
      expect(document.querySelector(selector).content, page).toBe(
        'Piped SSH job runner with cron schedules, live terminals, encrypted secrets, plugins and API',
      );
    }
  }
});

test('the landing page shows captured app features instead of a fabricated interface', async () => {
  const document = await readDocument(path.join(siteRoot, 'index.html'));
  const screenshots = [...document.querySelectorAll('main img')];
  expect(screenshots.map((image) => image.getAttribute('src'))).toEqual([
    './images/jobs.jpg',
    './images/job-editor.jpg',
    './images/host-selection.jpg',
    './images/hosts.jpg',
  ]);
  expect(screenshots[0].getAttribute('fetchpriority')).toBe('high');
  expect(screenshots[0].hasAttribute('loading')).toBe(false);
  expect(document.querySelector('main').textContent).not.toMatch(
    /Illustrative execution|Service healthy|exit 0/,
  );
  expect(document.querySelectorAll('main pre, main button, main input')).toHaveLength(0);
  expect(document.body.textContent).not.toMatch(/sample|temporary|illustrative/i);
  expect(document.body.textContent).not.toContain('Your choice.');
  expect(
    [...document.querySelectorAll('main > div span')].map((span) => span.textContent.trim()),
  ).toEqual(['Plugin system', 'Live terminals', 'Cron scheduling', 'Notifications']);
  for (const image of screenshots) {
    const bytes = await readFile(path.resolve(siteRoot, image.getAttribute('src')));
    expect([...bytes.subarray(0, 2)]).toEqual([255, 216]);
    const dimensions = bytes.indexOf(new Uint8Array([255, 192]));
    expect(dimensions).toBeGreaterThan(0);
    expect(image.height).toBe(bytes.readUInt16BE(dimensions + 5));
    expect(image.width).toBe(bytes.readUInt16BE(dimensions + 7));
  }
});

test('underlined link labels exclude surrounding whitespace', async () => {
  for (const page of pages) {
    const document = await readDocument(path.join(siteRoot, page));
    const links = [...document.querySelectorAll('a')].filter((link) =>
      [...link.classList].some((className) => className.split(':').at(-1) === 'underline'),
    );
    if (page !== '404.html') {
      expect(links.length, `${page}: no underlined content links were checked`).toBeGreaterThan(0);
    }
    for (const link of links) {
      expect(link.textContent, `${page}: ${link.href}`).toBe(link.textContent.trim());
    }
  }
});

test('inline technical references have a subtle background and include sudo', async () => {
  let checked = 0;
  for (const page of pages) {
    const document = await readDocument(path.join(siteRoot, page));
    for (const code of document.querySelectorAll('main code')) {
      if (code.closest('pre')) {
        expect(code.classList.contains('bg-white/10'), page).toBe(false);
        continue;
      }
      expect(code.classList.contains('bg-white/10'), `${page}: ${code.textContent}`).toBe(true);
      expect(code.classList.contains('rounded'), page).toBe(true);
      expect(code.classList.contains('px-1'), page).toBe(true);
      checked += 1;
    }
    const prose = document.querySelector('main').cloneNode(true);
    for (const code of prose.querySelectorAll('code, pre, script, style')) {
      code.remove();
    }
    expect(prose.textContent, page).not.toMatch(/\bsudo\b/i);
  }
  expect(checked).toBeGreaterThan(80);
  const guide = await readDocument(path.join(siteRoot, 'docs/index.html'));
  expect([...guide.querySelectorAll('#binary p code')].map(normalizedText)).toContain(
    'sudo systemctl stop piped',
  );
  expect([...guide.querySelectorAll('#binary p code')].map(normalizedText)).toContain(
    'sudo journalctl -u piped -f',
  );
});

test('internal navigation, document fragments, code targets, and source references resolve', async () => {
  for (const page of pages) {
    const document = await readDocument(path.join(siteRoot, page));
    const ids = [...document.querySelectorAll('[id]')].map((element) => element.id);
    expect(new Set(ids).size, page).toBe(ids.length);
    for (const button of document.querySelectorAll('[data-copy]')) {
      expect(document.getElementById(button.dataset.copy)?.tagName, page).toBe('CODE');
      expect(button.hidden, page).toBe(true);
    }
    for (const link of document.querySelectorAll('a')) {
      const target = new URL(link.getAttribute('href'), siteURL + page);
      expect(link.textContent.trim() || link.getAttribute('aria-label'), page).toBeTruthy();
      if (target.origin === 'https://dj0rdj3.github.io') {
        expect(target.pathname, page).toMatch(/^\/piped\//);
        let relative = target.pathname.slice('/piped/'.length);
        if (relative.endsWith('/') || relative === '') {
          relative += 'index.html';
        }
        expect(pages, `${page}: ${target}`).toContain(relative);
        if (target.hash) {
          const destination = await readDocument(path.join(siteRoot, relative));
          expect(
            destination.getElementById(target.hash.slice(1)),
            `${page}: ${target}`,
          ).not.toBeNull();
        }
      } else if (target.pathname.startsWith('/dj0rdj3/piped/blob/main/')) {
        const reference = path.join(
          webRoot,
          '..',
          target.pathname.slice('/dj0rdj3/piped/blob/main/'.length),
        );
        const markdown = await readFile(reference, 'utf8');
        if (target.hash) {
          const headings = [...markdown.matchAll(/^#{1,6} (.+)$/gm)].map((match) =>
            match[1]
              .toLowerCase()
              .replace(/[^\w -]/g, '')
              .replaceAll(' ', '-'),
          );
          expect(headings, `${page}: ${target}`).toContain(target.hash.slice(1));
        }
      }
    }
    for (const image of document.querySelectorAll('img')) {
      expect(image.alt, page).not.toBe('');
      expect(Number(image.width), page).toBeGreaterThan(0);
      expect(Number(image.height), page).toBeGreaterThan(0);
      await readFile(path.resolve(siteRoot, path.dirname(page), image.getAttribute('src')));
    }
  }
});

test('setup tabs preserve crawlable instructions, shared sections and ordered contents', async () => {
  const document = await readDocument(path.join(siteRoot, 'docs/index.html'));
  const list = document.querySelector('[role="tablist"]');
  expect(list.hidden).toBe(true);
  expect(list.getAttribute('aria-label')).toBe('Installation method');
  const tabs = [...list.querySelectorAll('[role="tab"]')];
  expect(tabs.map(normalizedText)).toEqual(['Binary', 'Docker']);
  expect(list.previousElementSibling.tagName).toBe('P');
  const binary = document.getElementById('setup-binary');
  const docker = document.getElementById('docker');
  expect(binary.hidden).toBe(false);
  expect(docker.hidden).toBe(false);
  expect(binary.querySelector('#download')).not.toBeNull();
  expect(binary.querySelector('#systemd-unit')).not.toBeNull();
  expect(docker.querySelector('#download')).toBeNull();
  expect(docker.querySelector('#docker-run')).not.toBeNull();
  for (const id of ['https', 'nginx-with-a-self-signed-certificate', 'first-job']) {
    expect(document.getElementById(id).closest('[data-setup-panel]')).toBeNull();
  }
  const contents = document.querySelector('nav[aria-label="On this page"]');
  const links = [...contents.querySelectorAll('a')];
  expect(links.map((link) => link.getAttribute('href'))).toEqual([
    '#before-you-start',
    '#install',
    '#initialize',
    '#binary',
    '#docker',
    '#https',
    '#nginx-with-a-self-signed-certificate',
    '#first-job',
  ]);
  for (const link of links) {
    const target = document.getElementById(link.getAttribute('href').slice(1));
    expect(link.dataset.setupFor).toBe(target.closest('[data-setup-panel]')?.dataset.setupPanel);
    expect(link.hidden).toBe(false);
  }
});

test('documentation matches supported defaults and preserves installation and trust boundaries', async () => {
  const configuration = await readDocument(path.join(siteRoot, 'docs/configuration/index.html'));
  const defaults = await readFile(path.join(webRoot, '../.env.example'), 'utf8');
  const keys = [...defaults.matchAll(/^(PIPED_[A-Z_]+)=(.*)$/gm)];
  expect(configuration.querySelectorAll('tbody tr')).toHaveLength(keys.length);
  for (const [, key, value] of keys) {
    const row = [...configuration.querySelectorAll('tbody tr')].find((row) =>
      row.textContent.includes(key),
    );
    expect(row, key).toBeDefined();
    if (value) {
      expect(row.querySelector('th span').textContent.trim(), key).toBe(value);
    }
  }
  const quickstart = await readDocument(path.join(siteRoot, 'docs/index.html'));
  const scriptCommand = quickstart.getElementById('install-script');
  expect(scriptCommand.textContent).toBe(
    'curl -fsSL https://raw.githubusercontent.com/dj0rdj3/piped/main/install.sh | sh',
  );
  expect(quickstart.getElementById('initialize-script').textContent).toBe(
    'piped keygen && piped register && piped',
  );
  const examples = [...quickstart.querySelectorAll('#install pre code')];
  expect(examples.indexOf(scriptCommand)).toBeLessThan(
    examples.indexOf(quickstart.getElementById('download')),
  );
  const installer = await readFile(path.join(webRoot, '../install.sh'), 'utf8');
  expect(installer).toContain('version=v1.1.1');
  expect(installer).toContain('bin_directory=/usr/local/lib/piped\n');
  const download = quickstart.getElementById('download').textContent;
  expect(download).toContain('staging=$(mktemp -d)');
  expect(download).toContain('releases/download/v1.1.1');
  expect(download).toContain('asset="piped-$(uname -m');
  expect(download.indexOf('sha256sum -c -')).toBeLessThan(download.indexOf('sudo install -m 755'));
  expect(download).not.toContain('sudo curl');
  const initialize = quickstart.getElementById('initialize-command').textContent;
  expect(initialize).toContain('/var/lib/piped');
  expect(normalizedText(configuration.querySelector('#private-config'))).toContain(
    'PIPED_ENV_FILE',
  );
  const deployment = quickstart;
  const unit = deployment.getElementById('systemd-unit').textContent;
  const operations = await readFile(path.join(webRoot, '../docs/OPERATIONS.md'), 'utf8');
  const documentedManual = /### Manual download[\s\S]*?```bash\n([\s\S]*?)\n```/.exec(
    operations,
  )[1];
  expect(download).toBe(documentedManual);
  const documentedUnit = /## Run the binary on boot[\s\S]*?```ini\n([\s\S]*?)\n```/.exec(
    operations,
  )[1];
  expect(unit).toBe(documentedUnit);
  expect(unit).toContain('ExecStart=/usr/local/lib/piped/piped\n');
  expect(unit).toContain('WorkingDirectory=/var/lib/piped');
  expect(unit).toContain('Type=exec');
  expect(unit).toContain('User=piped');
  expect(unit).toContain('Group=piped');
  expect(unit).toContain('WantedBy=multi-user.target');
  expect(normalizedText(deployment.querySelector('#binary'))).toContain(
    '/etc/systemd/system/piped.service',
  );
  expect(deployment.getElementById('systemd-setup').textContent).toContain(
    'sudo useradd --system --user-group',
  );
  expect(deployment.getElementById('systemd-setup').textContent).toContain(
    'sudo chown -R piped:piped /var/lib/piped',
  );
  expect(deployment.getElementById('systemd-setup').textContent).toContain(
    'sudo chown -R piped:piped /usr/local/lib/piped',
  );
  expect(normalizedText(deployment.querySelector('#binary'))).not.toMatch(
    /systemctl --user|journalctl --user|enable-linger|systemd\/user/,
  );
  expect(unit).toContain('UMask=0077');
  expect(unit).toContain('NoNewPrivileges=true');
  expect(deployment.getElementById('systemd-start').textContent).toContain(
    'sudo systemctl enable --now piped',
  );
  expect(deployment.getElementById('systemd-start').textContent).toContain(
    'sudo systemctl daemon-reload',
  );
  const redirect = await readDocument(path.join(siteRoot, 'docs/deployment/index.html'));
  expect(redirect.querySelector('meta[http-equiv="refresh"]').content).toBe('0; url=/piped/docs/');
  expect(redirect.querySelector('link[rel="canonical"]').href).toBe(siteURL + 'docs/');
  expect(redirect.querySelector('meta[name="robots"]').content).toBe('noindex, follow');
  expect(redirect.querySelector('main a').getAttribute('href')).toBe('/piped/docs/');
  expect(await readFile(path.join(siteRoot, 'public/sitemap.xml'), 'utf8')).not.toContain(
    '/docs/deployment/',
  );
  expect(deployment.getElementById('docker-run').textContent).toContain('docker compose up -d');
  expect(deployment.getElementById('docker-init').textContent).toContain(
    'docker compose run --rm --no-deps piped keygen',
  );
  expect(deployment.getElementById('docker-env').textContent).toContain(
    'PIPED_PUBLIC_URL=https://',
  );
  const maintenance = await readDocument(path.join(siteRoot, 'docs/maintenance/index.html'));
  expect(normalizedText(maintenance.querySelector('#backups'))).toContain(
    'including any remaining WAL files',
  );
  const hosts = await readDocument(path.join(siteRoot, 'docs/hosts/index.html'));
  expect(normalizedText(hosts.querySelector('#trust'))).toContain('before authentication');
  const jobs = await readDocument(path.join(siteRoot, 'docs/jobs/index.html'));
  expect(normalizedText(jobs.querySelector('#execution'))).toContain(
    'cannot guarantee exactly-once',
  );
  expect(normalizedText(jobs.querySelector('#secrets'))).toContain('cannot be reliably masked');
  expect(normalizedText(jobs.querySelector('#output'))).toContain(
    'The default retention period is 30 days.',
  );
});

test('maintenance has its own linked page while installation retains setup and bookmark links', async () => {
  const maintenance = await readDocument(path.join(siteRoot, 'docs/maintenance/index.html'));
  const installation = await readDocument(path.join(siteRoot, 'docs/index.html'));
  const sections = ['backups', 'restores', 'upgrades', 'troubleshooting'];
  expect([...maintenance.querySelectorAll('article section')].map((section) => section.id)).toEqual(
    sections,
  );
  expect(
    [...maintenance.querySelectorAll('nav[aria-label="On this page"] a')].map((link) => link.hash),
  ).toEqual(sections.map((id) => '#' + id));
  for (const id of sections) {
    expect(installation.querySelector('section#' + id)).toBeNull();
  }
  for (const id of ['backups', 'upgrades']) {
    expect(installation.getElementById(id).getAttribute('href')).toBe(
      '/piped/docs/maintenance/#' + id,
    );
  }
  expect(normalizedText(maintenance.getElementById('backups'))).toContain(
    'piped export /secure/installation.piped-backup',
  );
  const restores = normalizedText(maintenance.getElementById('restores'));
  expect(restores).toContain('Piped never overwrites an existing installation');
  expect(restores).toContain(
    'enter a new connection string (DSN) for an empty database; input is hidden',
  );
  expect(restores).toContain('Piped never reuses the archived DSN');
  expect(normalizedText(maintenance.getElementById('upgrades'))).toContain(
    'Writes and scheduled work stay paused',
  );
  expect(normalizedText(maintenance.getElementById('troubleshooting'))).toContain(
    'Piped never automatically replays writes or terminal input',
  );
  for (const page of pages.filter((page) => page.startsWith('docs/'))) {
    const document = await readDocument(path.join(siteRoot, page));
    const canonical = new URL(document.querySelector('link[rel="canonical"]').href).pathname;
    for (const nav of document.querySelectorAll(
      'nav[aria-label="Documentation"], nav[aria-label="Mobile documentation"]',
    )) {
      expect(nav.querySelectorAll('a[href="/piped/docs/maintenance/"]'), page).toHaveLength(1);
      expect(nav.querySelector('a[aria-current="page"]').getAttribute('href'), page).toBe(
        canonical,
      );
    }
  }
});

test.each([
  ['x86_64', 'success', 'amd64'],
  ['aarch64', 'success', 'arm64'],
  ['arm64', 'success', 'arm64'],
  ['riscv64', 'success', null],
  ['x86_64', 'download-failure', null],
  ['aarch64', 'manifest-failure', null],
  ['x86_64', 'checksum-failure', null],
])(
  'installation commands select %s and gate startup on %s',
  async (architecture, mode, expected) => {
    const fixture = await mkdtemp(path.join(webRoot, '.tooling-check-install-commands-'));
    onTestFinished(() => rm(fixture, { recursive: true, force: true }));
    const mockBin = path.join(fixture, 'mocks');
    const installBin = path.join(fixture, 'local-bin');
    const dataDirectory = path.join(fixture, 'data');
    await mkdir(mockBin);
    await mkdir(installBin);
    const command = await readFile(path.join(webRoot, 'tests/site/fixtures/install-command.sh'));
    for (const name of ['curl', 'uname', 'sudo']) {
      await writeFile(path.join(mockBin, name), command, { mode: 0o700 });
    }
    const binary = path.join(webRoot, 'tests/site/fixtures/piped.sh');
    const digest = createHash('sha256')
      .update(await readFile(binary))
      .digest('hex');
    const document = await readDocument(path.join(siteRoot, 'docs/index.html'));
    const script = [
      document.getElementById('download').textContent,
      document.getElementById('initialize-command').textContent,
    ]
      .join(' &&\n')
      .replaceAll('/usr/local/lib/piped', path.join(fixture, 'local-lib/piped'))
      .replaceAll('/usr/local/bin', installBin)
      .replaceAll('/var/lib/piped', dataDirectory);
    const env = {
      ...process.env,
      PATH: `${mockBin}:${installBin}:${process.env.PATH}`,
      PIPED_TEST_ARCH: architecture,
      PIPED_TEST_MODE: mode,
      PIPED_TEST_BINARY: binary,
      PIPED_TEST_HASH: mode === 'checksum-failure' ? '0'.repeat(64) : digest,
      PIPED_TEST_CALLS: path.join(fixture, 'calls'),
      PIPED_TEST_DOWNLOAD_URL: path.join(fixture, 'url'),
    };
    const execution = promisify(execFile)('bash', ['-c', script], { cwd: fixture, env });
    if (expected) {
      await execution;
      expect(await readFile(env.PIPED_TEST_DOWNLOAD_URL, 'utf8')).toBe(
        `https://github.com/dj0rdj3/piped/releases/download/v1.1.1/piped-${expected}\n`,
      );
      expect(await readFile(env.PIPED_TEST_CALLS, 'utf8')).toBe('keygen\nregister\nserve\n');
      expect((await stat(path.join(installBin, 'piped'))).mode & 0o777).toBe(0o755);
      expect((await stat(dataDirectory)).mode & 0o777).toBe(0o700);
    } else {
      await expect(execution).rejects.toThrow();
      await expect(readFile(env.PIPED_TEST_CALLS)).rejects.toMatchObject({ code: 'ENOENT' });
      await expect(stat(dataDirectory)).rejects.toMatchObject({ code: 'ENOENT' });
      await expect(stat(path.join(installBin, 'piped'))).rejects.toMatchObject({ code: 'ENOENT' });
    }
  },
);

test('the site refuses active third-party content and keeps all executable assets local', async () => {
  for (const page of pages) {
    const document = await readDocument(path.join(siteRoot, page));
    const policy = document.querySelector('meta[http-equiv="Content-Security-Policy"]').content;
    for (const directive of [
      "default-src 'none'",
      "script-src 'self'",
      "style-src 'self'",
      "connect-src 'none'",
      "base-uri 'none'",
      "form-action 'none'",
    ]) {
      expect(policy, page).toContain(directive);
    }
    expect(policy, page).not.toMatch(/unsafe-inline|unsafe-eval|https:/);
    expect(document.querySelectorAll('iframe, object, embed, base, [style]'), page).toHaveLength(0);
    for (const element of document.querySelectorAll('*')) {
      expect(
        [...element.attributes].some((attribute) => /^on/i.test(attribute.name)),
        page,
      ).toBe(false);
    }
    const scripts = [...document.querySelectorAll('script:not([type="application/ld+json"])')];
    const expectedScripts = ['/copy.js'];
    if (page === 'docs/index.html') {
      expectedScripts.push('/setup.js');
    }
    if (page.startsWith('docs/')) {
      expectedScripts.push('/contents.js');
    }
    expect(
      scripts.map((script) => script.getAttribute('src')),
      page,
    ).toEqual(expectedScripts);
    for (const script of scripts) {
      expect(script.type, page).toBe('module');
      expect(script.textContent, page).toBe('');
    }
    expect(document.querySelector('link[rel="stylesheet"]').getAttribute('href'), page).toBe(
      '/style.css',
    );
  }
});

test('the Pages build emits independent HTML routes and local Tailwind assets without application code', async (t) => {
  const fixture = await mkdtemp(path.join(webRoot, '.tooling-check-site-'));
  t.onTestFinished(() => rm(fixture, { recursive: true, force: true }));
  await promisify(execFile)(
    execPath,
    [
      path.join(webRoot, 'node_modules/vite/bin/vite.js'),
      'build',
      '--config',
      path.join(webRoot, 'site.vite.config.js'),
      '--outDir',
      fixture,
    ],
    { cwd: webRoot, timeout: 30000 },
  );
  for (const page of pages) {
    const document = await readDocument(path.join(fixture, page));
    expect(document.querySelector('h1')).not.toBeNull();
    expect(
      document.querySelector('meta[http-equiv="Content-Security-Policy"]').content,
    ).not.toContain('unsafe-inline');
    const script = document.querySelector('script[type="module"]').getAttribute('src');
    expect(script).toMatch(/^\/piped\/assets\/.+\.js$/);
    expect(document.querySelector('link[rel="stylesheet"]').getAttribute('href')).toMatch(
      /^\/piped\/assets\/.+\.css$/,
    );
    for (const element of document.querySelectorAll('script[src], link[href], img[src]')) {
      const value = element.getAttribute('src') || element.getAttribute('href');
      if (value.startsWith('/piped/')) {
        await readFile(path.join(fixture, value.slice('/piped/'.length)));
      }
    }
  }
  const assets = await readdir(path.join(fixture, 'assets'));
  const css = await readFile(
    path.join(
      fixture,
      'assets',
      assets.find((file) => file.endsWith('.css')),
    ),
    'utf8',
  );
  expect(css).toContain('#b5e543');
  expect(css).toContain('.text-accent');
  expect(css).toContain('@media');
  const javascript = await readFile(
    path.join(
      fixture,
      'assets',
      assets.find((file) => file.endsWith('.js')),
    ),
    'utf8',
  );
  expect(javascript.length).toBeLessThan(2500);
  expect(javascript).not.toMatch(
    /__PIPED_DEVELOPMENT__|piped_list_users|\/api\/|createApp|localStorage|fetch\(/,
  );
  expect(await readdir(fixture)).not.toContain('.env');
  expect(await readdir(fixture)).not.toContain('data');
  expect(await readFile(path.join(fixture, 'github-social-preview.jpg'))).toEqual(
    await readFile(path.join(webRoot, '../docs/github-social-preview.jpg')),
  );
}, 40000);

test('official plugins have separate opt-in distribution and a complete Proxmox guide', async () => {
  const overview = await readDocument(path.join(siteRoot, 'docs/official-plugins/index.html'));
  expect(overview.querySelector('h1').textContent).toBe('Official plugins');
  expect(
    overview.querySelector('article a[href="/piped/docs/official-plugins/proxmox/"]'),
  ).not.toBeNull();
  const distribution = normalizedText(overview.getElementById('distribution'));
  expect(distribution).toContain('separate .piped-plugin packages');
  expect(distribution).toContain('outside the Piped executable');
  expect(distribution).toContain('disabled by default');
  const guide = await readDocument(path.join(siteRoot, 'docs/official-plugins/proxmox/index.html'));
  expect(guide.querySelector('h1').textContent).toBe('Proxmox plugin');
  expect(guide.querySelector('a[href="#installation"]').textContent.trim()).toBe(
    'Download and install',
  );
  const installation = normalizedText(guide.getElementById('installation'));
  for (const value of [
    'piped-plugins.tar.gz',
    'proxmox.piped-plugin',
    'APPROVALS',
    'PIPED_PLUGIN_APPROVALS',
    'sha256sum -c SHA256SUMS',
  ]) {
    expect(installation).toContain(value);
  }
  expect(
    guide.querySelector('article a[href="https://github.com/dj0rdj3/piped/releases"]'),
  ).not.toBeNull();
  expect(guide.querySelector('article').textContent).not.toMatch(
    /go build|go run|GOOS=|GOARCH=|CGO_ENABLED=/,
  );
  const connection = normalizedText(guide.getElementById('connection'));
  for (const value of [
    'New server',
    'Default',
    'Sync automatically',
    '32 servers',
    'Guest IDs can overlap between servers',
    'Manual Sync also runs all configured servers',
    'failure apply to all servers',
    'name is already in use',
  ]) {
    expect(connection).toContain(value);
  }
  expect(connection).toContain('Token username');
  expect(connection).toContain('USER@REALM!TOKEN_NAME');
  expect(connection).toContain('TOKEN_SECRET');
  expect(connection).toContain('Syncing saves connection changes with the import options');
  expect(connection).toContain('Saved connection values are encrypted and cannot be read back');
  const permissions = normalizedText(guide.getElementById('permissions'));
  expect(permissions).toContain('VM.Audit on /vms');
  expect(permissions).toContain('Sys.Audit on /nodes');
  const options = normalizedText(guide.getElementById('options'));
  for (const value of [
    'Domain',
    'SSH username',
    '15 minutes',
    'Include tags',
    'Include pools',
    'Test connection and preview',
    'Save and sync',
    'without saving again',
  ]) {
    expect(options).toContain(value);
  }
  const status = normalizedText(guide.getElementById('status'));
  for (const value of [
    'Proxmox sync',
    'saved HTTPS endpoint',
    'Unconfigured endpoint',
    'ten seconds',
    'The default is Disabled',
    'Successful syncs do not send',
    'not retried or replayed after restart',
  ]) {
    expect(status).toContain(value);
  }
  const manifest = JSON.parse(
    await readFile(path.join(webRoot, '../bundled-plugins/proxmox/package/manifest.json'), 'utf8'),
  );
  const form = manifest.views[0].components.find((component) => component.type === 'form');
  expect(manifest.connections[0].insecure_skip_verify).toBe(true);
  expect(connection).toContain('HTTPS connections verify the server certificate by default');
  expect(connection).toContain('explicitly clear Verify server certificate for that connection');
  expect(connection).toContain('PIPED_PLUGIN_CA_FILE');
  expect(connection).toContain('leave verification enabled');
  expect(connection).toContain('an impersonated endpoint could receive your API token');
  const guideText = normalizedText(guide.querySelector('article'));
  for (const field of form.fields) {
    expect(guideText).toContain(field.section);
    expect(guideText).toContain(field.label.split(' (')[0]);
  }
  for (const label of [form.label, form.clean_label, form.connection_preview_label]) {
    expect(options).toContain(label);
  }
  const ownership = normalizedText(guide.getElementById('ownership'));
  expect(ownership).toContain('keep every existing host field, secret, and version');
  expect(ownership).toMatch(/without taking ownership of that host or blocking other new imports/);
  const columns = manifest.views[0].components.find(
    (component) => component.type === 'table',
  ).columns;
  expect(columns.find((column) => column.key === 'status').label).toBe('Status');
  for (const decision of [
    'Will import',
    'Already exists - skipped',
    'Skipped - no usable address',
  ]) {
    expect(options).toContain(decision);
  }
  for (const document of [overview, guide]) {
    for (const nav of document.querySelectorAll(
      'nav[aria-label="Documentation"], nav[aria-label="Mobile documentation"]',
    )) {
      expect(nav.querySelector('a[aria-current="page"]').getAttribute('href')).toBe(
        new URL(document.querySelector('link[rel="canonical"]').href).pathname,
      );
    }
  }
});

test('the app uses the shared terminal favicon and locks page scrolling for open dialogs', async () => {
  const document = await readDocument(path.join(webRoot, 'index.html'));
  const icon = document.querySelector('link[rel="icon"]');
  expect(icon.getAttribute('type')).toBe('image/svg+xml');
  expect(icon.getAttribute('href')).toBe('/favicon.svg');
  expect(await readFile(path.join(webRoot, 'public/favicon.svg'), 'utf8')).toBe(
    await readFile(path.join(siteRoot, 'public/favicon.svg'), 'utf8'),
  );
  const favicon = new window.DOMParser().parseFromString(
    await readFile(path.join(webRoot, 'public/favicon.svg'), 'utf8'),
    'image/svg+xml',
  );
  expect(favicon.querySelector('rect').getAttribute('fill')).toBe('#b5e543');
  expect(favicon.querySelector('path').getAttribute('stroke')).toBe('#0b0d0a');
  expect(document.documentElement.classList.contains('has-[dialog[open]]:overflow-hidden')).toBe(
    true,
  );
  expect(document.documentElement.classList.contains('[scrollbar-gutter:stable]')).toBe(true);
});
