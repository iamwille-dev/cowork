import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { promisify } from 'node:util';
import type { RequestContext } from '@mastra/core/request-context';
import { DockerTemplate, type DockerSandbox, type DockerTemplateOptions } from '@mastra/docker';
import { chromium } from 'playwright';
import { z } from 'zod';
import { requireToolApproval, webApprovalRequired, workspaceRunId, type ToolGrant } from '../approvals.ts';
import { dockerSandboxAvailable, prepareDockerTaskTemplate, withDockerTaskSandbox } from '../docker-workspace.ts';
import { guardrailReply } from '../guardrails/feedback.ts';
import type { Task } from './developer.ts';
import { implementationAgent, implementationToolChoice } from './implementation-agent.ts';

const require = createRequire(import.meta.url);
const dependencies = Object.fromEntries(['next', 'react', 'react-dom'].map((name) => {
  const { version } = require(`${name}/package.json`);
  return [name, z.string().regex(/^\d+\.\d+\.\d+$/).parse(version)];
}));
function createTemplate(dockerOptions?: DockerTemplateOptions['dockerOptions']) {
  const packages = Object.entries(dependencies).map(([name, version]) => `${name}@${version}`).join(' ');
  return new DockerTemplate({ baseImage: 'node:22-slim', dockerOptions }).setWorkdir('/workspace').runCmd(
    `npm install --ignore-scripts --no-audit --no-fund --save-exact ${packages}`,
  );
}
let template = createTemplate();

export async function warmNextProjectTemplate() {
  if (dockerSandboxAvailable()) await prepareDockerTaskTemplate((options) => {
    template = createTemplate(options);
    return template;
  });
}
const projectFiles = [
  { path: 'package.json', content: JSON.stringify({
    name: 'cowork-next-project', private: true, scripts: { dev: 'next dev', build: 'next build', start: 'next start' }, dependencies,
  }, null, 2) + '\n' },
  { path: 'next.config.mjs', content: 'export default { experimental: { cpus: 1 } };\n' },
];
const file = z.object({
  path: z.string().max(140).regex(/^(?:app|components|lib|public)\/(?:[\w()[\]-]+\/)*[\w.-]+\.(?:js|jsx|css|json|svg|txt)$/),
  content: z.string(),
});
const project = z.object({ files: z.array(file).min(2).max(24) });
type ProjectFile = z.infer<typeof file>;

function readNextProject(text: string): ProjectFile[] {
  try {
    const source = text.trim().replace(/^```(?:json)?\s*\n([\s\S]*?)\n```$/i, '$1');
    const { files } = project.parse(JSON.parse(source));
    const paths = new Set(files.map(({ path }) => path));
    if (paths.size === files.length && ['layout', 'page'].every((name) => paths.has(`app/${name}.jsx`) || paths.has(`app/${name}.js`)) &&
        files.every(({ content }) => !content.includes('\0')) && Buffer.byteLength(JSON.stringify(files)) <= 80 * 1024) return files;
  } catch {
    // The model must return a complete, bounded source tree before Docker can run it.
  }
  throw new Error('The Developer agent did not return a valid Next.js project.');
}

const writeProject = `
const fs = require('node:fs');
const path = require('node:path');
for (const { path: filename, content } of JSON.parse(Buffer.from(process.argv[1], 'base64'))) {
  fs.mkdirSync(path.dirname(filename), { recursive: true });
  fs.writeFileSync(filename, content);
}`;

const previewOrigin = 'http://127.0.0.1:3000';
const previewResources = new Set(['document', 'stylesheet', 'image', 'font']);
type ExecuteCommand = NonNullable<DockerSandbox['executeCommand']>;
const previewRequest = `
const target = new URL(process.argv[1], '${previewOrigin}');
if (target.origin !== '${previewOrigin}') process.exit(1);
(async () => {
  const response = await fetch(target, { redirect: 'manual', signal: AbortSignal.timeout(6000) });
  const chunks = [];
  let size = 0;
  for await (const chunk of response.body) {
    size += chunk.length;
    if (size > 3 * 1024 * 1024) throw new Error('Preview response too large');
    chunks.push(chunk);
  }
  console.log(JSON.stringify({ status: response.status, contentType: response.headers.get('content-type'), body: Buffer.concat(chunks).toString('base64') }));
})().catch(() => process.exit(1));`;

async function requestPreview(execute: ExecuteCommand, path: string, abortSignal: AbortSignal) {
  const result = await execute('node', ['-e', previewRequest, '--', path], {
    timeout: 8_000, abortSignal, maxRetainedBytes: 4 * 1024 * 1024 + 1024,
  });
  if (result.exitCode !== 0) throw new Error('The Next.js server did not respond inside Docker.');
  const { status, contentType, body } = JSON.parse(result.stdout) as { status: number; contentType: string | null; body: string };
  return { status, contentType: contentType ?? 'application/octet-stream', body: Buffer.from(body, 'base64') };
}

async function capturePreview(execute: ExecuteCommand, signal: AbortSignal) {
  const ready = await execute('node', ['-e', `
    (async () => {
      while (true) {
        try { const response = await fetch('${previewOrigin}', { signal: AbortSignal.timeout(2000) });
          if (response.ok) { await response.body.cancel(); return; }
          if (response.status >= 400) process.exit(1);
        } catch {}
        await new Promise((resolve) => setTimeout(resolve, 200));
      }
    })();`], { timeout: 12_000, abortSignal: signal });
  if (ready.exitCode !== 0) throw new Error('The Next.js app did not serve its home page inside Docker.');

  const browser = await chromium.launch({ timeout: 10_000 });
  try {
    const page = await browser.newPage({ viewport: { width: 1280, height: 800 }, javaScriptEnabled: false, serviceWorkers: 'block' });
    let requests = 0;
    await page.route('**/*', async (route) => {
      const request = route.request();
      const url = new URL(request.url());
      if (url.origin !== previewOrigin || request.method() !== 'GET' || !previewResources.has(request.resourceType()) || ++requests > 32) {
        return route.abort();
      }
      let response;
      try { response = await requestPreview(execute, url.pathname + url.search, signal); }
      catch { return route.abort(); }
      await route.fulfill({ ...response, headers: { 'X-Content-Type-Options': 'nosniff' } });
    });
    const response = await page.goto(previewOrigin, { timeout: 15_000 });
    if (!response?.ok()) throw new Error('The Next.js home page did not render in Chromium.');
    return await page.screenshot({ timeout: 8_000 });
  } finally {
    await browser.close();
  }
}

async function archiveProject(files: ProjectFile[]) {
  const directory = await mkdtemp(join(tmpdir(), 'cowork-next-'));
  try {
    const source = join(directory, 'project');
    for (const { path, content } of files) {
      const destination = join(source, path);
      await mkdir(dirname(destination), { recursive: true });
      await writeFile(destination, content);
    }
    const archive = join(directory, 'project.tar.gz');
    await promisify(execFile)('tar', ['-czf', archive, '-C', source, '.'], { timeout: 5_000 });
    return await readFile(archive);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
}

export async function implementNextProject(task: Task, plan: string, requestContext?: RequestContext) {
  const signal = AbortSignal.timeout(125_000);
  const prompt = `${task.Title}\n\n${task.Brief}\n\nImplementation plan:\n${plan}`;
  const generated = await implementationAgent.generate(prompt, {
    system: 'Implement the requested project using the Next.js App Router in JavaScript and plain CSS. Use next, react and react-dom, the only installed packages. Build and runtime are offline. Include the root layout and a visible home page under app/. Use local resources and system fonts. Return only a JSON object with a files array of objects containing path and content strings. Use relative paths under app, components, lib or public with js, jsx, css, json, svg or txt extensions. Cowork supplies package.json and next.config.mjs. The entire JSON response must be at most 80 KiB across 24 files.',
    toolChoice: implementationToolChoice(prompt), maxSteps: 4, requestContext,
    abortSignal: AbortSignal.any([signal, AbortSignal.timeout(55_000)]),
    requireToolApproval: requireToolApproval(requestContext?.getRaw('toolGrants') as ToolGrant[] | undefined),
    autoResumeSuspendedTools: false, runId: workspaceRunId(task.WorkspaceID),
  });
  if (generated.tripwire) throw new Error(guardrailReply(generated.tripwire));
  if (generated.finishReason === 'suspended') throw new Error(webApprovalRequired);
  return runNextProject(task.ID, readNextProject(generated.text), signal);
}

async function runNextProject(taskID: string, source: ProjectFile[], signal: AbortSignal) {
  const files = [...projectFiles, ...source];
  const screenshot = await withDockerTaskSandbox(taskID, template, signal, async (sandbox) => {
    const execute = sandbox.executeCommand?.bind(sandbox);
    if (!execute) throw new Error('The Docker sandbox cannot execute commands.');
    const payload = Buffer.from(JSON.stringify(files)).toString('base64');
    const staged = await execute('node', ['-e', writeProject, '--', payload], { abortSignal: signal });
    if (staged.exitCode !== 0) throw new Error('Could not copy the Next.js source into Docker.');
    const build = await execute('node', ['../node_modules/next/dist/bin/next', 'build'], {
      timeout: 75_000, abortSignal: signal, maxRetainedBytes: 4000,
    });
    if (build.exitCode !== 0) {
      const detail = (build.stderr.trim() || build.stdout.trim()).slice(-1000);
      throw new Error(`Next.js build failed in Docker.${detail ? `\n${detail}` : ''}`);
    }
    await sandbox.processes.spawn('node ../node_modules/next/dist/bin/next start --hostname 127.0.0.1 --port 3000', {
      cwd: '/workspace/project', stdinMode: 'ignore', maxRetainedBytes: 0, timeout: 40_000,
    });
    return capturePreview(execute, signal);
  });
  const archive = await archiveProject(files);
  const html = '<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Next.js preview</title><style>body{margin:0}img{display:block;width:100%;height:auto}</style></head><body>' +
    `<img alt="Preview of the built Next.js app" src="data:image/png;base64,${screenshot.toString('base64')}"></body></html>`;
  return { html, screenshot, archive };
}
