import { AsyncLocalStorage } from 'node:async_hooks';
import type { Processor } from '@mastra/core/processors';
import type { RequestContext } from '@mastra/core/request-context';

type Invocation = {
  ModelID: string;
  Provider: string;
  DurationMS: number;
  Status: 'succeeded' | 'failed';
  InputTokens?: number;
  OutputTokens?: number;
  CostUSD?: number;
};
type Pending = { started: number; model: string; provider: string; index: number };
type Collector = { invocations: Invocation[]; pending: Map<number, Pending>; next: number };
const telemetry = new AsyncLocalStorage<Collector>();
function collectorFor(context?: Pick<RequestContext,'getRaw'>): Collector | undefined {
  const getter=context?.getRaw('coworkTelemetry');
  return telemetry.getStore() ?? (typeof getter==='function' ? getter() as Collector : undefined);
}

export function bindWorkerTelemetry(context: Pick<RequestContext,'setRaw'>, parent?: Pick<RequestContext,'getRaw'>) {
  const collector=collectorFor(parent);
  if (collector) context.setRaw('coworkTelemetry',()=>collector);
}
const allowed = /^[A-Za-z0-9_:.+/-]{1,200}$/;
const label = (value: unknown) => typeof value === 'string' && allowed.test(value) ? value : 'unknown';
const record = (value: unknown): Record<string, unknown> =>
  value !== null && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : {};
const nonnegative = (value: unknown) => typeof value === 'number' && Number.isFinite(value) && value >= 0 ? value : undefined;
const tokens = (value: unknown) => Number.isSafeInteger(value) ? nonnegative(value) : nonnegative(record(value).total);

function invocationCost(metadata: unknown, raw: unknown, usage: unknown) {
  const routerMetadata = record(record(metadata).openrouter);
  const providerUsage = record(record(raw).usage ?? record(record(raw).body).usage);
  const rawUsage = record(record(usage).raw);
  return nonnegative(record(routerMetadata.usage).cost) ?? nonnegative(routerMetadata.cost) ??
    nonnegative(providerUsage.cost) ?? nonnegative(rawUsage.cost);
}

function finish(pending: Pending, status: Invocation['Status'], usage?: unknown, metadata?: unknown, raw?: unknown, collector=telemetry.getStore()) {
  if (!collector?.pending.delete(pending.index)) return;
  const value = record(usage);
  const cost = invocationCost(metadata, raw, usage);
  collector.invocations.push({
    ModelID: pending.model, Provider: pending.provider, DurationMS: Math.max(0, Math.round(performance.now() - pending.started)), Status: status,
    InputTokens: tokens(value.inputTokens ?? value.promptTokens ?? value.prompt_tokens ?? value.input_tokens),
    OutputTokens: tokens(value.outputTokens ?? value.completionTokens ?? value.completion_tokens ?? value.output_tokens),
    CostUSD: cost,
  });
}

// This processor observes only model invocation metadata. Prompts, generated
// text, tool arguments, credentials and raw provider responses never leave it.
export const workerTelemetryProcessor = {
  id: 'cowork-worker-telemetry',
  processInput({messageList}) { return messageList; },
  processLLMRequest({ model, state, requestContext }) {
    const collector = collectorFor(requestContext);
    if (!collector) return;
    const pending: Pending = { started: performance.now(), model: label(model.modelId), provider: label(model.provider), index: collector.next++ };
    state.coworkInvocation = pending;
    delete state.coworkUsage;
    delete state.coworkMetadata;
    delete state.coworkFinishReason;
    collector.pending.set(pending.index, pending);
  },
  processOutputStep({ state, usage, providerMetadata, finishReason, messageList, requestContext }) {
    const pending=state.coworkInvocation as Pending|undefined;
    if (pending) finish(pending, finishReason === 'error' || finishReason === 'content-filter' ? 'failed' : 'succeeded', usage, providerMetadata, undefined, collectorFor(requestContext));
    return messageList;
  },
  processLLMResponse({ state, rawResponse, fromCache, chunks, requestContext }) {
    const pending = state.coworkInvocation as Pending | undefined;
    if (!pending) return;
    if (fromCache) {
      collectorFor(requestContext)?.pending.delete(pending.index);
      return;
    }
    const finishChunk = chunks.findLast(chunk => chunk.type === 'finish' || chunk.type === 'step-finish');
    const payload = record(finishChunk?.payload);
    const usage = record(payload.output).usage ?? payload.usage ?? payload.totalUsage ?? record(rawResponse).usage ?? record(record(rawResponse).body).usage;
    const metadata = payload.providerMetadata ?? record(payload.metadata).providerMetadata;
    const reason = payload.finishReason ?? record(payload.stepResult).reason;
    // The output-step hook supplies usage when the provider's finish chunk
    // does not contain it. Never copy the previous step's usage.
    if (usage || rawResponse) finish(pending, reason === 'error' || reason === 'content-filter' ? 'failed' : 'succeeded', usage, metadata, rawResponse, collectorFor(requestContext));
  },
  processAPIError({ state, requestContext }) {
    const pending = state.coworkInvocation as Pending | undefined;
    if (pending) finish(pending, 'failed', undefined, undefined, undefined, collectorFor(requestContext));
  },
} satisfies Processor;

export async function captureWorkerTelemetry<T extends object>(runId: string | undefined, execute: () => Promise<T>) {
  if (!runId) return execute();
  const collector: Collector = { invocations: [], pending: new Map(), next: 0 };
  return telemetry.run(collector, async () => {
    let result: T | { Error: string };
    try {
      result = await execute();
    } catch {
      result = { Error: 'Cowork could not finish the agent run.' };
    }
    for (const pending of collector.pending.values()) finish(pending, 'failed');
    return { ...result, Telemetry: { Invocations: collector.invocations } };
  });
}
