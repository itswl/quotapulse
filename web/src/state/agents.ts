// The agents: who acts beside the person. Several pages name them — the
// owner of a problem, an entry in the log, the responder — so the list is
// shared. A change to an agent arrives on the stream as "settings".
import { listAgents } from '../api/endpoints';
import type { AgentView } from '../api/types';
import { resource } from './resource';

export const agents = resource(listAgents, ['settings', 'incidents']);

/** An agent by id, from the list as last fetched. */
export function agentById(id: string | undefined): AgentView | undefined {
  if (!id) return undefined;
  return agents.data.value?.find((each) => each.id === id);
}
