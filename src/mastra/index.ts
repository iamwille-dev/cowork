import { Mastra } from '@mastra/core';
import { agents, coworkStorage } from './agents/index.ts';
import { agentRequestClassifier } from './classifiers/agent-request.ts';
import { scheduledActionWorkflow } from './workflows/scheduled-action.ts';
import { developerWorkflow } from './workflows/developer.ts';
import { backgroundTaskWorkflow } from './workflows/background-task.ts';

export const mastra = new Mastra({
  agents,
  storage: coworkStorage,
  scheduler: { tickIntervalMs: 1000 },
  classifiers: { agentRequest: agentRequestClassifier },
  server: { host: "127.0.0.1" },
  workflows: { developerTask: developerWorkflow, backgroundTask: backgroundTaskWorkflow, scheduledAction: scheduledActionWorkflow },
});
