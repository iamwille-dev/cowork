import { CopilotRuntime, InMemoryAgentRunner, createCopilotRuntimeHandler } from '@copilotkit/runtime/v2';

// Conversation history and submissions are supplied by Cowork to the chat view.
process.env.COPILOTKIT_TELEMETRY_DISABLED ??= 'true';

export const GET = createCopilotRuntimeHandler({
  runtime: new CopilotRuntime({ agents: {}, runner: new InMemoryAgentRunner() }),
  basePath: '/api/copilotkit',
});
