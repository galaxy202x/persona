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
  private writeOrder: number = 0;
  private timelineHighlightsSeq: number = 0;
  private timelineHighlightsOrder: number = 0;
  private intelligentUIV1Seq: number = 0;
  private intelligentUIV1Order: number = 0;
  private visualAnswersDensitySeq: number = 0;
  private visualAnswersDensityOrder: number = 0;

  constructor(model: ClientModel, host: ClientAssistantLabsHost) {
    this.model = model;
    this.host = host;
  }

  private filterAssistantResult(
    result: Record<string, Object>,
    changedField: 'timeline_highlights' | 'intelligent_ui_v1' | 'visual_answers_density',
    order: number,
    overlappedTimeline: boolean,
    overlappedIntelligent: boolean,
    overlappedDensity: boolean
  ): Record<string, Object> {
    const skipTimeline = changedField !== 'timeline_highlights' &&
      (overlappedTimeline || this.model.timelineHighlightsSaving || this.timelineHighlightsOrder > order);
    const skipIntelligent = changedField !== 'intelligent_ui_v1' &&
      (overlappedIntelligent || this.model.intelligentUIV1Saving || this.intelligentUIV1Order > order);
    const skipDensity = changedField !== 'visual_answers_density' &&
      (overlappedDensity || this.model.visualAnswersDensitySaving || this.visualAnswersDensityOrder > order);
    if (!skipTimeline && !skipIntelligent && !skipDensity) return result;
    const filtered: Record<string, Object> = {};
    for (const key of Object.keys(result)) {
      if (key === 'timeline_highlights' && skipTimeline) continue;
      if (key === 'intelligent_ui_v1' && skipIntelligent) continue;
      if (key === 'visual_answers_density' && skipDensity) continue;
      filtered[key] = result[key];
    }
    return filtered;
  }

  async setTimelineHighlights(value: boolean): Promise<boolean> {
    const model = this.model, repo = this.host.repository();
    if ((!model.connected && !model.demo) || !repo || model.timelineHighlightsSaving) return false;
    if (!model.timelineHighlightsSupported) return false;
    const expected = model.timelineHighlights;
    if (expected === value) return true;
    const generation = model.connectionGeneration(), scope = model.scope(), manager = model.profile.manager || model.rosterDefaultId || '';
    const seq = ++this.timelineHighlightsSeq;
    const order = ++this.writeOrder;
    this.timelineHighlightsOrder = order;
    const overlappedIntelligent = model.intelligentUIV1Saving;
    const overlappedDensity = model.visualAnswersDensitySaving;
    const isCurrent = (): boolean => this.host.owns(generation, scope) && this.host.repository() === repo && seq === this.timelineHighlightsSeq;
    const admit = (): boolean => isCurrent() && (model.connected || model.demo);
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildTimelineHighlightsTogglePayload(value, expected);
    model.timelineHighlightsSaving = true;
    model.timelineHighlightsError = '';
    model.timelineHighlightsConflict = false;
    model.timelineHighlights = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', admit, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!isCurrent()) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['timeline_highlights'] !== value) {
        model.timelineHighlights = expected;
        model.timelineHighlightsError = 'failed';
        return false;
      }
      model.acceptAssistantSettings(
        this.filterAssistantResult(result, 'timeline_highlights', order, false, overlappedIntelligent, overlappedDensity),
        true
      );
      this.host.noteSettingsAccepted();
      this.host.refresh();
      return true;
    } catch (error) {
      if (!isCurrent()) return false;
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
      if (seq === this.timelineHighlightsSeq) model.timelineHighlightsSaving = false;
    }
  }

  async setIntelligentUIV1(value: boolean): Promise<boolean> {
    const model = this.model, repo = this.host.repository();
    if ((!model.connected && !model.demo) || !repo || model.intelligentUIV1Saving) return false;
    if (!model.intelligentUIV1Supported) return false;
    const expected = model.intelligentUIV1;
    if (expected === value) return true;
    const generation = model.connectionGeneration(), scope = model.scope(), manager = model.profile.manager || model.rosterDefaultId || '';
    const seq = ++this.intelligentUIV1Seq;
    const order = ++this.writeOrder;
    this.intelligentUIV1Order = order;
    const overlappedTimeline = model.timelineHighlightsSaving;
    const overlappedDensity = model.visualAnswersDensitySaving;
    const isCurrent = (): boolean => this.host.owns(generation, scope) && this.host.repository() === repo && seq === this.intelligentUIV1Seq;
    const admit = (): boolean => isCurrent() && (model.connected || model.demo);
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildIntelligentUIV1TogglePayload(value, expected);
    model.intelligentUIV1Saving = true;
    model.intelligentUIV1Error = '';
    model.intelligentUIV1Conflict = false;
    model.intelligentUIV1 = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', admit, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!isCurrent()) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['intelligent_ui_v1'] !== value) {
        model.intelligentUIV1 = expected;
        model.intelligentUIV1Error = 'failed';
        return false;
      }
      model.acceptAssistantSettings(
        this.filterAssistantResult(result, 'intelligent_ui_v1', order, overlappedTimeline, false, overlappedDensity),
        true
      );
      this.host.noteSettingsAccepted();
      this.host.refresh();
      return true;
    } catch (error) {
      if (!isCurrent()) return false;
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
      if (seq === this.intelligentUIV1Seq) model.intelligentUIV1Saving = false;
    }
  }

  async setVisualAnswersDensity(value: VisualAnswersDensity): Promise<boolean> {
    const model = this.model, repo = this.host.repository();
    if ((!model.connected && !model.demo) || !repo || model.visualAnswersDensitySaving) return false;
    if (!model.visualAnswersDensitySupported) return false;
    const expected = model.visualAnswersDensity;
    if (expected === value) return true;
    const generation = model.connectionGeneration(), scope = model.scope(), manager = model.profile.manager || model.rosterDefaultId || '';
    const seq = ++this.visualAnswersDensitySeq;
    const order = ++this.writeOrder;
    this.visualAnswersDensityOrder = order;
    const overlappedTimeline = model.timelineHighlightsSaving;
    const overlappedIntelligent = model.intelligentUIV1Saving;
    const isCurrent = (): boolean => this.host.owns(generation, scope) && this.host.repository() === repo && seq === this.visualAnswersDensitySeq;
    const admit = (): boolean => isCurrent() && (model.connected || model.demo);
    const path = '/api/v1/assistant' + (manager ? '?manager=' + segment(manager) : '');
    const payload = buildVisualAnswersDensityPayload(value, expected);
    model.visualAnswersDensitySaving = true;
    model.visualAnswersDensityError = '';
    model.visualAnswersDensityConflict = false;
    model.visualAnswersDensity = value;
    try {
      const result = await repo.call(path, 'PUT', payload, '', admit, false, undefined, false, undefined, managerHeaderMap(manager));
      if (!isCurrent()) return false;
      const resultManager = Wire.text(result, 'manager');
      if (manager && resultManager && resultManager !== manager || result['visual_answers_density'] !== value) {
        model.visualAnswersDensity = expected;
        model.visualAnswersDensityError = 'failed';
        return false;
      }
      model.acceptAssistantSettings(
        this.filterAssistantResult(result, 'visual_answers_density', order, overlappedTimeline, overlappedIntelligent, false),
        true
      );
      this.host.noteSettingsAccepted();
      this.host.refresh();
      return true;
    } catch (error) {
      if (!isCurrent()) return false;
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
      if (seq === this.visualAnswersDensitySeq) model.visualAnswersDensitySaving = false;
    }
  }
}
