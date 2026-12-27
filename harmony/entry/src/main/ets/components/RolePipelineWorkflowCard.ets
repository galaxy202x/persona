import {
  buildRolePipelineWorkflowRows,
  computeParallelGroupProgress,
  computeRolePipelineProgress,
  projectRolePipelineRowDetail,
  rolePipelineAttentionLine,
  rolePipelineCanCancel,
  rolePipelineCanResume,
  rolePipelinePrimaryReason,
  rolePipelineRecoveryActionAfterConfirmation,
  rolePipelineReceiptVerdictKey,
  rolePipelineRecoveryLabelKey,
  rolePipelineResumeLabelKey,
  rolePipelineStateLabelKey,
  rolePipelineStoppedStateFromSummary,
  rolePipelineSuggestedActions,
  rolePipelineTechnicalDetail
} from '../core/TasksKernel';
import type {
  RolePipelineAttentionLineView,
  RolePipelineAttempt,
  RolePipelineDocument,
  RolePipelineRework,
  RolePipelineSummaryView,
  RolePipelineVerifySeat,
  RolePipelineWorkflowRow
} from '../core/TasksKernel';
import { Colors } from '../design/Colors';
import { PersonaStatusPill } from '../design/NormalizedPrimitives';
import type { PersonaStatusTone } from '../design/NormalizedPrimitives';
import { PhoneStyle } from '../design/PhoneStyle';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { Disclosure } from './Disclosure';

@ComponentV2
export struct RolePipelineWorkflowCard {
  @Require @Param pipeline: RolePipelineDocument;
  @Param summary: RolePipelineSummaryView | undefined = undefined;
  @Param taskRawPhase: string = '';
  @Param compact: boolean = true;
  @Event onRecover: (action: string) => void = () => {};
  @Event onCancel: () => void = () => {};
  @Event onResume: () => void = () => {};
  @Local private selectedRowKey: string | undefined = undefined;
  @Local private receiptsExpanded: boolean = false;
  @Local private detailsExpanded: boolean = false;

  @Monitor('pipeline')
  onPipelineChanged(): void {
    this.receiptsExpanded = false;
    this.detailsExpanded = false;
  }

  private pillTone(tone: string): PersonaStatusTone {
    if (tone === 'teal') return 'teal';
    if (tone === 'working') return 'working';
    if (tone === 'needs') return 'needs';
    if (tone === 'danger') return 'danger';
    return 'neutral';
  }

  private rowList(): RolePipelineWorkflowRow[] {
    const stop = rolePipelineStoppedStateFromSummary(this.summary, this.taskRawPhase);
    const effective = this.summary && this.summary.effective_state
      ? this.summary.effective_state
      : this.pipeline.state;
    return buildRolePipelineWorkflowRows(this.pipeline, this.summary, stop, effective);
  }

  private attention(): RolePipelineAttentionLineView | undefined {
    if (!this.summary) return undefined;
    return rolePipelineAttentionLine(this.summary, rolePipelineStoppedStateFromSummary(this.summary, this.taskRawPhase));
  }

  private attentionText(): string {
    const line = this.attention();
    if (!line || !line.show) return '';
    const parts: string[] = [];
    if (line.wordKey) parts.push(tr(line.wordKey));
    if (line.handlerKey) {
      const handler = tr(line.handlerKey).replace('{role}', line.handlerRole);
      parts.push(line.retryKey
        ? handler + ' · ' + tr(line.retryKey).replace('{count}', String(line.retryCount)).replace('{max}', String(line.retryMax))
        : handler);
    }
    return parts.join(' · ');
  }

  private primaryReason(): string {
    const reason = rolePipelinePrimaryReason(this.summary);
    if (reason) return reason;
    if (!this.summary) return '';
    const stop = rolePipelineStoppedStateFromSummary(this.summary, this.taskRawPhase);
    const key = rolePipelineStateLabelKey(this.summary, stop);
    return key === 'workflow_stage_unknown' ? '' : tr(key);
  }

  private recover(action: string): void {
    Haptics.tap();
    if (!rolePipelineRecoveryActionAfterConfirmation(action, false)) {
      this.getUIContext().showAlertDialog({
        title: tr('role_pipeline_recovery_skip_title'),
        message: tr('role_pipeline_recovery_skip_message'),
        primaryButton: { value: tr('cancel'), action: () => {} },
        secondaryButton: {
          value: tr('role_pipeline_recovery_skip_confirm'),
          fontColor: Colors.danger,
          action: () => {
            const confirmed = rolePipelineRecoveryActionAfterConfirmation(action, true);
            if (confirmed) this.onRecover(confirmed);
          }
        }
      });
      return;
    }
    this.onRecover(action);
  }

  private cancel(): void {
    Haptics.tap();
    this.onCancel();
  }

  private retry(): void {
    Haptics.tap();
    this.onResume();
  }

  private chosenRow(list: readonly RolePipelineWorkflowRow[]): RolePipelineWorkflowRow | undefined {
    if (this.selectedRowKey === '') return undefined;
    if (this.selectedRowKey === undefined) {
      return list.find((r: RolePipelineWorkflowRow): boolean => r.index === this.pipeline.current && !r.seat);
    }
    return list.find((r: RolePipelineWorkflowRow): boolean => r.rowKey === this.selectedRowKey);
  }

  private rowTitle(row: RolePipelineWorkflowRow): string {
    return row.roleTitle || tr(row.titleKey);
  }

  @Builder evidenceBlock(summary: string, findings: readonly string[], artifactRef: string, head: string, problem: boolean) {
    Column({ space: Tokens.spaceXs }) {
      if (summary) {
        Text(summary)
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink)
          .copyOption(CopyOptions.LocalDevice)
          .width('100%')
      }
      if (findings.length > 0) {
        Column({ space: Tokens.spaceXxs }) {
          Text(tr(problem ? 'workflow_finding_label' : 'workflow_evidence'))
            .fontSize(Tokens.typeSize('caption', this.compact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(problem ? Colors.needs : Colors.secondary)
            .width('100%')
          ForEach(findings.slice(), (finding: string, idx: number) => {
            Text('• ' + finding)
              .fontSize(Tokens.typeSize('caption', this.compact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.ink)
              .copyOption(CopyOptions.LocalDevice)
              .width('100%')
          }, (finding: string, idx: number) => String(idx) + ':' + finding)
        }.width('100%').alignItems(HorizontalAlign.Start)
      }
      if (artifactRef) {
        Text(tr('workflow_artifact_prefix') + ': ' + artifactRef)
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .copyOption(CopyOptions.LocalDevice)
          .width('100%')
      }
      if (head) {
        Text(tr('workflow_commit_prefix') + ': ' + head)
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .copyOption(CopyOptions.LocalDevice)
          .width('100%')
      }
    }.width('100%').alignItems(HorizontalAlign.Start)
  }

  @Builder receiptCard(attempt: RolePipelineAttempt, keyId: string) {
    Column({ space: Tokens.spaceXs }) {
      Row({ space: Tokens.spaceXs }) {
        Text(attempt.role)
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
        Text(tr('workflow_round_label').replace('{round}', String(attempt.round)))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
        Text(tr(rolePipelineReceiptVerdictKey(attempt)))
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontWeight(FontWeight.Medium)
          .fontColor(!attempt.accepted || attempt.kind === 'blocked' || attempt.verdict === 'changes' ? Colors.needs : Colors.secondary)
      }.width('100%')
      if (attempt.reason) {
        Text(attempt.reason)
          .fontSize(Tokens.typeSize('caption', this.compact))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.needs)
          .width('100%')
      }
      this.evidenceBlock(
        attempt.summary,
        attempt.findings,
        attempt.artifact_ref,
        attempt.head,
        attempt.kind === 'blocked' || attempt.verdict === 'changes'
      )
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id(keyId)
  }

  build() {
    Column({ space: Tokens.spaceS }) {
      Row({ space: Tokens.spaceXs }) {
        Text(tr('workflow_heading'))
          .fontSize(Tokens.typeSize('sectionHeader', this.compact))
          .minFontScale(Tokens.typeMinScale('sectionHeader'))
          .maxFontScale(Tokens.typeMaxScale('sectionHeader'))
          .fontWeight(600)
          .fontColor(Colors.secondary)
          .layoutWeight(1)
        if (computeRolePipelineProgress(this.pipeline, this.summary)) {
          Text(tr('workflow_stage_progress')
            .replace('{done}', String(computeRolePipelineProgress(this.pipeline, this.summary)!.done))
            .replace('{total}', String(computeRolePipelineProgress(this.pipeline, this.summary)!.total)))
            .fontSize(Tokens.typeSize('caption', this.compact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontFeature(Tokens.tabularNumerals)
            .fontColor(Colors.secondary)
        }
      }.width('100%').alignItems(VerticalAlign.Center)

      if (this.attentionText()) {
        Row({ space: Tokens.spaceXs }) {
          Text(this.attentionText())
            .fontSize(Tokens.typeSize('caption', this.compact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(this.attention() && this.attention()!.attention === 'owner_action_required' ? Colors.needs : Colors.secondary)
            .maxLines(1)
            .textOverflow({ overflow: TextOverflow.Ellipsis })
            .layoutWeight(1)
          if (this.attention() && this.attention()!.total > 0) {
            Text(String(this.attention()!.step) + '/' + String(this.attention()!.total))
              .fontSize(Tokens.typeSize('caption', this.compact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontFeature(Tokens.tabularNumerals)
              .fontColor(Colors.secondary)
          }
        }.width('100%').alignItems(VerticalAlign.Center)
          .id('core_tasks.workflow.attention')
      }

      if (this.primaryReason()) {
        Text(this.primaryReason())
          .fontSize(Tokens.typeSize('secondary', this.compact))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.ink)
          .width('100%')
          .id('core_tasks.workflow.reason')
      }

      ForEach(this.rowList(), (row: RolePipelineWorkflowRow) => {
        Column({ space: Tokens.spaceXs }) {
          if (row.seat && row.stage.verify_seats.length > 0 && row.stage.verify_seats[0].role === row.seat.role) {
            Row({ space: Tokens.spaceXs }) {
              Text(tr('workflow_parallel_label'))
                .fontSize(Tokens.typeSize('caption', this.compact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.secondary)
              if (computeParallelGroupProgress(row.stage)) {
                Text(tr('workflow_group_finished')
                  .replace('{ended}', String(computeParallelGroupProgress(row.stage)!.ended))
                  .replace('{total}', String(computeParallelGroupProgress(row.stage)!.total)))
                  .fontSize(Tokens.typeSize('caption', this.compact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontFeature(Tokens.tabularNumerals)
                  .fontColor(Colors.secondary)
                Text(computeParallelGroupProgress(row.stage)!.shortHead)
                  .fontSize(Tokens.typeSize('caption', this.compact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
              }
            }.width('100%').padding({ top: Tokens.spaceXxs })
          }

          Disclosure({
            open: this.chosenRow(this.rowList())?.rowKey === row.rowKey,
            label: row.who ? (this.rowTitle(row) + ' · ' + row.who) : this.rowTitle(row),
            fullWidth: true,
            compact: this.compact,
            tint: Colors.ink,
            viewId: 'core_tasks.workflow.row.' + row.rowKey,
            onToggle: () => {
              const isOpen = this.chosenRow(this.rowList())?.rowKey === row.rowKey;
              this.selectedRowKey = isOpen ? '' : row.rowKey;
              this.receiptsExpanded = false;
            }
          })

          if (row.statusKey) {
            PersonaStatusPill({
              tone: this.pillTone(row.tone),
              label: tr(row.statusKey),
              identity: 'core_tasks.workflow.status.' + row.rowKey
            })
          }

          if (this.chosenRow(this.rowList())?.rowKey === row.rowKey) {
            Column({ space: Tokens.spaceXs }) {
              if (projectRolePipelineRowDetail(row, this.pipeline).deliveryUnconfirmed) {
                Text(tr('workflow_delivery_unconfirmed'))
                  .fontSize(Tokens.typeSize('caption', this.compact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.needs)
                  .width('100%')
              }
              if (row.parallel) {
                ForEach(row.stage.verify_seats.slice(0, 4), (s: RolePipelineVerifySeat) => {
                  if (s.summary || s.findings.length > 0) {
                    Column({ space: Tokens.spaceXxs }) {
                      Text(s.role)
                        .fontSize(Tokens.typeSize('caption', this.compact))
                        .minFontScale(Tokens.typeMinScale('caption'))
                        .maxFontScale(Tokens.typeMaxScale('caption'))
                        .fontWeight(FontWeight.Medium)
                        .fontColor(Colors.secondary)
                        .width('100%')
                      this.evidenceBlock(s.summary, s.findings, '', '', s.state === 'changes' || s.state === 'failed')
                    }.width('100%').alignItems(HorizontalAlign.Start)
                  }
                }, (s: RolePipelineVerifySeat) => s.role + '|' + s.state + '|' + s.summary)
              } else if (row.seat) {
                this.evidenceBlock(
                  row.seat.summary,
                  row.seat.findings,
                  '',
                  row.seat.head,
                  row.seat.state === 'changes' || row.seat.state === 'failed'
                )
              } else if (projectRolePipelineRowDetail(row, this.pipeline).latestAttempt) {
                this.receiptCard(
                  projectRolePipelineRowDetail(row, this.pipeline).latestAttempt!,
                  'core_tasks.workflow.latest.' + row.rowKey
                )
              } else {
                Text(tr('workflow_no_receipt'))
                  .fontSize(Tokens.typeSize('caption', this.compact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .width('100%')
                if (projectRolePipelineRowDetail(row, this.pipeline).fallbackHead) {
                  this.evidenceBlock('', [], '', projectRolePipelineRowDetail(row, this.pipeline).fallbackHead, false)
                }
              }

              if (projectRolePipelineRowDetail(row, this.pipeline).priorAttempts.length > 0 ||
                projectRolePipelineRowDetail(row, this.pipeline).reworkPackets.length > 0) {
                Disclosure({
                  open: this.receiptsExpanded,
                  label: tr('workflow_receipts'),
                  fullWidth: true,
                  compact: this.compact,
                  viewId: 'core_tasks.workflow.receipts.toggle.' + row.rowKey,
                  onToggle: () => { this.receiptsExpanded = !this.receiptsExpanded; }
                })
                if (this.receiptsExpanded) {
                  Column({ space: Tokens.spaceS }) {
                    ForEach(projectRolePipelineRowDetail(row, this.pipeline).priorAttempts.slice(), (attempt: RolePipelineAttempt, idx: number) => {
                      this.receiptCard(attempt, 'core_tasks.workflow.prior.' + String(idx))
                    }, (attempt: RolePipelineAttempt, idx: number) => String(idx) + '|' + attempt.role + '|' + String(attempt.round))
                    ForEach(projectRolePipelineRowDetail(row, this.pipeline).reworkPackets.slice(), (pkt: RolePipelineRework) => {
                      Column({ space: Tokens.spaceXxs }) {
                        Text(tr('workflow_rework_round').replace('{round}', String(pkt.round)))
                          .fontSize(Tokens.typeSize('caption', this.compact))
                          .minFontScale(Tokens.typeMinScale('caption'))
                          .maxFontScale(Tokens.typeMaxScale('caption'))
                          .fontColor(Colors.secondary)
                          .width('100%')
                        this.evidenceBlock(pkt.summary, pkt.findings, pkt.artifact_ref, pkt.head, true)
                      }.width('100%').alignItems(HorizontalAlign.Start)
                    }, (pkt: RolePipelineRework) => String(pkt.round) + '|' + pkt.head)
                  }.width('100%').alignItems(HorizontalAlign.Start)
                }
              }
            }
            .width('100%')
            .padding(Tokens.spaceM)
            .backgroundColor(Colors.control)
            .borderRadius(Tokens.radiusControl)
            .alignItems(HorizontalAlign.Start)
            .id('core_tasks.workflow.detail.' + row.rowKey)
          }
        }
        .width('100%')
        .padding({ left: row.seat ? Tokens.spaceM : 0 })
        .alignItems(HorizontalAlign.Start)
      }, (row: RolePipelineWorkflowRow) => row.rowKey + '|' + row.statusKey)

      if (this.summary && rolePipelineTechnicalDetail(this.summary)) {
        Column({ space: Tokens.spaceXs }) {
          Disclosure({
            open: this.detailsExpanded,
            label: tr('role_pipeline_technical_details'),
            fullWidth: true,
            compact: this.compact,
            viewId: 'core_tasks.workflow.technical.toggle',
            onToggle: () => { this.detailsExpanded = !this.detailsExpanded; }
          })
          if (this.detailsExpanded) {
            Text(rolePipelineTechnicalDetail(this.summary))
              .fontSize(Tokens.typeSize('caption', this.compact))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .wordBreak(WordBreak.BREAK_ALL)
              .copyOption(CopyOptions.LocalDevice)
              .width('100%')
              .padding(Tokens.spaceS)
              .backgroundColor(Colors.control)
              .borderRadius(Tokens.radiusControl)
              .id('core_tasks.workflow.technical.detail')
          }
        }.width('100%').alignItems(HorizontalAlign.Start)
      }

      if (this.summary && rolePipelineSuggestedActions(this.summary).length > 0) {
        Column({ space: Tokens.spaceXs }) {
          Text(tr('role_pipeline_recovery_title'))
            .fontSize(Tokens.typeSize('caption', this.compact))
            .minFontScale(Tokens.typeMinScale('caption'))
            .maxFontScale(Tokens.typeMaxScale('caption'))
            .fontWeight(FontWeight.Medium)
            .fontColor(Colors.secondary)
            .width('100%')
          Row({ space: Tokens.spaceXs }) {
            ForEach(rolePipelineSuggestedActions(this.summary), (action: string) => {
              Button({ type: ButtonType.Capsule }) {
                Text(tr(rolePipelineRecoveryLabelKey(action)))
                  .fontSize(Tokens.typeSize('caption', this.compact))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(FontWeight.Medium)
                  .fontColor(Colors.ink)
                  .maxLines(1)
              }
              .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
              .backgroundColor(Colors.control)
              .id('core_tasks.workflow.recover.' + action)
              .onClick(() => { this.recover(action); })
            }, (action: string) => action)
          }.width('100%').alignItems(VerticalAlign.Center)
        }.width('100%').alignItems(HorizontalAlign.Start)
          .id('core_tasks.workflow.recovery')
      }

      if (this.summary && (rolePipelineCanCancel(this.summary) || rolePipelineCanResume(this.summary))) {
        Row({ space: Tokens.spaceXs }) {
          if (rolePipelineCanCancel(this.summary)) {
            Button({ type: ButtonType.Capsule }) {
              Text(tr('cancel'))
                .fontSize(Tokens.typeSize('caption', this.compact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .maxLines(1)
            }
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .id('core_tasks.workflow.cancel')
            .onClick(() => { this.cancel(); })
          }
          if (rolePipelineCanResume(this.summary) && this.summary) {
            Button({ type: ButtonType.Capsule }) {
              Text(tr(rolePipelineResumeLabelKey(this.summary)))
                .fontSize(Tokens.typeSize('caption', this.compact))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .maxLines(1)
            }
            .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
            .backgroundColor(Colors.control)
            .id('core_tasks.workflow.resume')
            .onClick(() => { this.retry(); })
          }
        }.width('100%').alignItems(VerticalAlign.Center)
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .padding(Tokens.spaceL)
    .backgroundColor(Colors.surface)
    .borderRadius(PhoneStyle.cardRadius)
    .id('core_tasks.detail.workflow')
  }
}
