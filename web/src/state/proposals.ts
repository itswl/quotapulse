// What agents ask the person to decide, while it waits. A proposal opens an
// approval incident and closes it when decided, so "incidents" on the stream
// is when the list changes.
import { listProposals } from '../api/endpoints';
import { resource } from './resource';

export const pendingProposals = resource(() => listProposals('pending'), ['incidents']);
