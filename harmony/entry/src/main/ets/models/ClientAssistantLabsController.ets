import { HttpFailure } from '../platform/HubTransport';
import { type HubRepository, segment } from './HubRepository';
import { managerHeaderMap } from './ClientBootstrap';
import { Wire } from './Wire';
import {
  buildIntelligentUIV1TogglePayload,
  buildTimelineHighlightsTogglePayload,
  buildVisualAnswersDensityPayload
} from '../core/LabsSettings';
import type { VisualAnswersDensity } from '../core/LabsSettings';
import type { ClientModel } from './ClientModel';

export interface ClientAssistantLabsHost {
  repository: () => HubRepository | undefined;
  nextRevision: () => number;
  revision: () => number;
  owns: (generation: number, scope: string) => boolean;
  noteSettingsAccepted: () => void;
  refresh: () => void;
  failure: (error: Error) => void;
}

export class ClientAssistantLabsController {
  private readonly model: ClientModel;
  private readonly host: ClientAssistantLabsHost;

  constructor(model: ClientModel, host: ClientAssistantLabsHost) {
    this.model = model;
    this.host = host;
  }

  async setTimelineHighlights(value: boolean): Promise<boolean> {
    const model = this.model, repo = this.host.repository();
    if ((!model.connected && !model.demo) || !repo || model.timelineHighlightsSaving) return false;
    if (!model.timelineHighlightsSupported) return false;
    const expected = model.timelineHighlights;
    if (expected === value) return true;
    const generation = model.connectionGeneration(), scope = model.scope(), manager = model.profile.manager || model.rosterDefaultId || '';
    const rev = this.host.nextRevision();
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildTimelineHighlightsTogglePayload(value, expected);
    model.timelineHighlightsSaving = true;
    model.timelineHighlightsError = '';
    model.timelineHighlightsConflict = false;
    model.timelineHighlights = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.host.owns(generation, scope) || this.host.repository() !== repo || rev !== this.host.revision()) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['timeline_highlights'] !== value) {
        model.timelineHighlights = expected;
        model.timelineHighlightsError = 'failed';
        return false;
      }
      model.acceptAssistantSettings(result, true);
      this.host.noteSettingsAccepted();
      this.host.refresh();
      return true;
    } catch (error) {
      if (!this.host.owns(generation, scope) || this.host.repository() !== repo || rev !== this.host.revision()) return false;
      model.timelineHighlights = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        model.timelineHighlightsConflict = true;
        model.timelineHighlightsError = 'labs_conflict_notice';
        model.refreshAssistantSettings().catch((): void => {});
      } else {
        model.timelineHighlightsError = error instanceof Error ? error.message : 'failed';
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (this.host.owns(generation, scope) && rev === this.host.revision()) model.timelineHighlightsSaving = false;
    }
  }

  async setIntelligentUIV1(value: boolean): Promise<boolean> {
    const model = this.model, repo = this.host.repository();
    if ((!model.connected && !model.demo) || !repo || model.intelligentUIV1Saving) return false;
    if (!model.intelligentUIV1Supported) return false;
    const expected = model.intelligentUIV1;
    if (expected === value) return true;
    const generation = model.connectionGeneration(), scope = model.scope(), manager = model.profile.manager || model.rosterDefaultId || '';
    const rev = this.host.nextRevision();
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildIntelligentUIV1TogglePayload(value, expected);
    model.intelligentUIV1Saving = true;
    model.intelligentUIV1Error = '';
    model.intelligentUIV1Conflict = false;
    model.intelligentUIV1 = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.host.owns(generation, scope) || this.host.repository() !== repo || rev !== this.host.revision()) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['intelligent_ui_v1'] !== value) {
        model.intelligentUIV1 = expected;
        model.intelligentUIV1Error = 'failed';
        return false;
      }
      model.acceptAssistantSettings(result, true);
      this.host.noteSettingsAccepted();
      this.host.refresh();
      return true;
    } catch (error) {
      if (!this.host.owns(generation, scope) || this.host.repository() !== repo || rev !== this.host.revision()) return false;
      model.intelligentUIV1 = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        model.intelligentUIV1Conflict = true;
        model.intelligentUIV1Error = 'labs_conflict_notice';
        model.refreshAssistantSettings().catch((): void => {});
      } else {
        model.intelligentUIV1Error = error instanceof Error ? error.message : 'failed';
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (this.host.owns(generation, scope) && rev === this.host.revision()) model.intelligentUIV1Saving = false;
    }
  }

  async setVisualAnswersDensity(value: VisualAnswersDensity): Promise<boolean> {
    const model = this.model, repo = this.host.repository();
    if ((!model.connected && !model.demo) || !repo || model.visualAnswersDensitySaving) return false;
    if (!model.visualAnswersDensitySupported) return false;
    const expected = model.visualAnswersDensity;
    if (expected === value) return true;
    const generation = model.connectionGeneration(), scope = model.scope(), manager = model.profile.manager || model.rosterDefaultId || '';
    const rev = this.host.nextRevision();
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildVisualAnswersDensityPayload(value, expected);
    model.visualAnswersDensitySaving = true;
    model.visualAnswersDensityError = '';
    model.visualAnswersDensityConflict = false;
    model.visualAnswersDensity = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', undefined, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!this.host.owns(generation, scope) || this.host.repository() !== repo || rev !== this.host.revision()) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['visual_answers_density'] !== value) {
        model.visualAnswersDensity = expected;
        model.visualAnswersDensityError = 'failed';
        return false;
      }
      model.acceptAssistantSettings(result, true);
      this.host.noteSettingsAccepted();
      this.host.refresh();
      return true;
    } catch (error) {
      if (!this.host.owns(generation, scope) || this.host.repository() !== repo || rev !== this.host.revision()) return false;
      model.visualAnswersDensity = expected;
      if (error instanceof HttpFailure && (error.status === 409 || error.code === 'configuration_conflict')) {
        model.visualAnswersDensityConflict = true;
        model.visualAnswersDensityError = 'labs_conflict_notice';
        model.refreshAssistantSettings().catch((): void => {});
      } else {
        model.visualAnswersDensityError = error instanceof Error ? error.message : 'failed';
        this.host.failure(error as Error);
      }
      return false;
    } finally {
      if (this.host.owns(generation, scope) && rev === this.host.revision()) model.visualAnswersDensitySaving = false;
    }
  }
}
