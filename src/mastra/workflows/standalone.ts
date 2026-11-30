import type { RequestContext } from '@mastra/core/request-context';
import { chromium } from 'playwright';
import { liveModel } from '../agents/index.ts';
import { implementationAgent, implementationToolChoice } from './implementation-agent.ts';
import { guardrailReply } from '../guardrails/feedback.ts';
import type { Task } from './developer.ts';
import { requireToolApproval, webApprovalRequired, workspaceRunId, type ToolGrant } from '../approvals.ts';

export const staticPreviewPolicy = "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:";

export function standaloneDocument(text: string) {
  const html = text.match(/<html(?=[\s>])[^>]*>[\s\S]*?<\/html\s*>/i)?.[0];
  if (!html || !/<body(?=[\s>])[^>]*>[\s\S]*<\/body\s*>/i.test(html)) return;
  const document = '<!doctype html>\n' + html;
  if (Buffer.byteLength(document) <= 256 * 1024) return document;
}

export async function implementStandalone(_sandbox: unknown, task: Task, _plan: string, requestContext?: RequestContext) {
  if (!task.UI) {
    throw new Error('The built-in runner supports UI previews. Implementation of other tasks requires a configured sandbox runner.');
  }
  if (!liveModel) throw new Error('A configured model is required to implement a standalone UI.');
  const abortSignal = AbortSignal.timeout(50_000);
  const prompt = `${task.Title}\n\n${task.Brief}`;
  const system = 'Implement the actual page and every requested section as one complete HTML document with embedded CSS, a viewport meta tag, and responsive layouts. Use system fonts and self-contained assets. Omit external resources, forms, scripts, and meta refresh. Return only the HTML document, from <!doctype html> through </html>.';
  for (const correction of ['', ' The previous attempt did not yield a complete document. Write a smaller self-contained page that explicitly closes the head, body, and html elements.']) {
    const result = await implementationAgent.generate(prompt, {
      system: system + correction,
      toolChoice: implementationToolChoice(prompt), maxSteps: 4, requestContext, abortSignal,
      requireToolApproval: requireToolApproval(requestContext?.getRaw('toolGrants') as ToolGrant[] | undefined), autoResumeSuspendedTools: false,
      runId: workspaceRunId(task.WorkspaceID),
    });
    if (result.tripwire) throw new Error(guardrailReply(result.tripwire));
    if (result.finishReason === 'suspended') throw new Error(webApprovalRequired);
    const html = standaloneDocument(result.text);
    if (html) return { html };
  }
  throw new Error('The model did not produce a complete standalone HTML page.');
}

export async function captureStandalonePreview(html: string) {
  const url = 'http://127.0.0.1/preview.html';
  for (let attempt = 0; ; attempt++) {
    const browser = await chromium.launch();
    try {
      const page = await browser.newPage({ viewport: { width: 1280, height: 800 }, javaScriptEnabled: false });
      await page.route('**/*', (route) => route.request().isNavigationRequest() && route.request().url() === url
        ? route.fulfill({ contentType: 'text/html; charset=utf-8', headers: { 'content-security-policy': staticPreviewPolicy }, body: html })
        : route.abort());
      await page.goto(url, { timeout: 8_000 });
      if (!(await page.locator('body').innerText({ timeout: 3_000 })).trim()) throw new Error('The preview rendered without visible text.');
      return await page.screenshot({ fullPage: true, timeout: 8_000 });
    } catch (error) {
      if (attempt > 0 || browser.isConnected()) throw error;
    } finally {
      await browser.close();
    }
  }
}
