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
import { guardrailMessages, guardrailReply } from '../guardrails/feedback.ts';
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
const projectFile = z.object({ path: z.string(), content: z.string() });
const project = z.object({ files: z.array(projectFile).min(1).max(24) });
type ProjectFile = z.infer<typeof projectFile>;
const projectPath = /^(?:app|components|lib|public)\/(?:[\w()[\]-]+\/)*[\w.-]+\.(?:js|jsx|css|json|svg|txt)$/;
const rootLayout = {
  path: 'app/layout.jsx',
  content: 'export default function RootLayout({ children }) {\n  return <html lang="en"><body>{children}</body></html>;\n}\n',
};

class NextProjectSourceError extends Error {}

function readNextProject(text: string): ProjectFile[] {
  const fenced = text.match(/(?:^|\n)[ \t]*```(?:json)?[ \t]*\r?\n([\s\S]*?)\r?\n[ \t]*```(?=\s|$)/i)?.[1];
  let decoded: unknown;
  try {
    decoded = JSON.parse(fenced ?? text);
  } catch {
    throw new NextProjectSourceError('The response did not contain a complete JSON file list.');
  }
  const parsed = project.safeParse(decoded);
  if (!parsed.success) throw new NextProjectSourceError('The file list must have 1 to 24 entries with a path and source text for each.');

  const files = parsed.data.files.map(({ path, content }) => ({ path: path.replace(/^(?:\.\/)?(?:src\/)?/, ''), content }));
  if (files.some(({ path, content }) => path.length > 140 || !projectPath.test(path) || content.includes('\0'))) {
    throw new NextProjectSourceError('At least one file used an unsupported path, extension, or binary content.');
  }
  const paths = new Set(files.map(({ path }) => path));
  if (paths.size !== files.length) throw new NextProjectSourceError('Two files used the same path.');
  if (!files.some(({ path, content }) => /^app\/page\.jsx?$/.test(path) && content.trim())) {
    throw new NextProjectSourceError('The home page at app/page.jsx or app/page.js was missing or empty.');
  }
  if (Buffer.byteLength(JSON.stringify(files)) > 80 * 1024) throw new NextProjectSourceError('The source exceeded 80 KiB.');
  if (!paths.has('app/layout.jsx') && !paths.has('app/layout.js')) files.push(rootLayout);
  return files;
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

export async function generateNextProject(task: Task, plan: string, signal: AbortSignal, requestContext?: RequestContext) {
  const prompt = `${task.Title}\n\n${task.Brief}\n\nImplementation plan:\n${plan}`;
  const instructions = 'Implement the requested Next.js App Router project in JavaScript and plain CSS. Build and runtime are offline. Use only next, react and react-dom, relative imports, local resources and system fonts. Put the visible home page in app/page.jsx. Cowork supplies package.json, next.config.mjs, and a default root layout if you omit one. Return only a JSON object with a files array. Each entry has a path and the complete content of that file. Use paths under app, components, lib or public and js, jsx, css, json, svg or txt extensions. Keep the response below 80 KiB and 24 files.';
  let issue: string | undefined;
  let attemptedRetry = false;
  for (const timeout of [80_000, 35_000]) {
    if (signal.aborted) break;
    attemptedRetry = issue !== undefined;
    const system = issue ? `${instructions}\nPrevious attempt: ${issue} Produce a compact, complete version using app/page.jsx and only the essential supporting files. Omit a custom layout unless needed.` : instructions;
    const generated = await implementationAgent.generate(prompt, {
      system, toolChoice: implementationToolChoice(prompt), maxSteps: 4, requestContext,
      modelSettings: { maxOutputTokens: issue ? 8_000 : 12_000 },
      providerOptions: { openrouter: { reasoning: { effort: 'low' } } },
      structuredOutput: { schema: project, jsonPromptInjection: 'auto', errorStrategy: 'warn' },
      abortSignal: AbortSignal.any([signal, AbortSignal.timeout(timeout)]),
      requireToolApproval: requireToolApproval(requestContext?.getRaw('toolGrants') as ToolGrant[] | undefined),
      autoResumeSuspendedTools: false, runId: workspaceRunId(task.WorkspaceID),
    });
    if (generated.tripwire) throw new Error(guardrailReply(generated.tripwire));
    if (generated.finishReason === 'suspended') throw new Error(webApprovalRequired);
    if (generated.finishReason === 'content-filter') throw new Error(guardrailMessages.moderation);
    if (generated.finishReason === 'aborted') {
      issue = 'The model ran out of time.';
    } else if (generated.finishReason === 'error') {
      issue = 'The model provider did not complete the response.';
    } else {
      try {
        // Read the final text so output guardrail redactions also apply to the saved source.
        return readNextProject(generated.text);
      } catch (error) {
        if (!(error instanceof NextProjectSourceError)) throw error;
        issue = generated.finishReason === 'length' ? 'The response was cut off.' : error.message;
      }
    }
  }
  const outcome = attemptedRetry ? 'failed after retrying' : 'failed';
  throw new Error(`Next.js source generation ${outcome}. ${issue ?? 'The task ran out of time.'}`);
}

export async function implementNextProject(task: Task, plan: string, requestContext?: RequestContext) {
  const signal = AbortSignal.timeout(135_000);
  const source = await generateNextProject(task, plan, AbortSignal.any([signal, AbortSignal.timeout(110_000)]), requestContext);
  return runNextProject(task.ID, source, signal);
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
