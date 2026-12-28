import { common } from '@kit.AbilityKit';
import { util } from '@kit.ArkTS';
import { fileIo, picker } from '@kit.CoreFileKit';
import { i18n } from '@kit.LocalizationKit';
import { Colors } from '../../design/Colors';
import { PhoneStyle } from '../../design/PhoneStyle';
import { Tokens } from '../../design/Tokens';
import { tr } from '../../design/Strings';
import { clientLocale } from '../../core/ClientLocale';
import {
  HEALTH_HISTORY_DATASETS,
  formatHealthHistorySampleType,
  healthHistoryRowKey
} from '../../core/HealthHistory';
import type {
  HealthArchiveSampleHistoryRow,
  HealthHistoryDataset,
  HealthHistoryRow,
  HealthIntakeHistoryRow,
  HealthStrengthHistoryRow
} from '../../core/HealthHistory';
import { ClientModel } from '../../models/ClientModel';
import { HealthHistoryModel } from '../../models/HealthHistoryModel';
import { Haptics } from '../../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../../platform/NativeEnvironment';

/**
 * Permanent host-owned Health read-only history & NDJSON export section (#41710).
 *
 * Works even when the Health extension is disabled, uninstalled with data retained,
 * or absent in core-only builds, with strict Manager / `mid` isolation.
 */
@ComponentV2
export struct HealthReadOnlyHistorySection {
  @Require @Param model: ClientModel;
  @Param manager: string = '';
  @Param machineId: string = '';
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local private history: HealthHistoryModel = new HealthHistoryModel();
  @Local private savingExport: boolean = false;
  private active: boolean = false;
  private saveRevision: number = 0;

  aboutToAppear(): void {
    this.active = true;
    this.saveRevision++;
    if (!this.model.demo) {
      this.history.open(this.model, this.manager, this.machineId, this.model.rosterDefaultId).catch(() => {});
    }
  }

  aboutToDisappear(): void {
    this.active = false;
    this.saveRevision++;
    this.savingExport = false;
    this.history.dispose();
  }

  @Monitor('model', 'model.profile', 'model.rosterDefaultId', 'manager', 'machineId')
  ownerChanged(): void {
    this.saveRevision++;
    this.savingExport = false;
    if (!this.active) return;
    if (this.model.demo) {
      this.history.dispose();
      return;
    }
    this.history.open(this.model, this.manager, this.machineId, this.model.rosterDefaultId).catch(() => {});
  }

  @Monitor('model.connected')
  connectionChanged(): void {
    if (!this.active || this.model.demo) return;
    if (this.model.connected) {
      this.history.refresh().catch(() => {});
    }
  }

  private isCompact(): boolean {
    return this.compact || this.env.isCompactSlab;
  }

  private locale(): string {
    return clientLocale(i18n.System.getSystemLanguage());
  }

  private formatNumber(value: number, maxFraction: number = 1): string {
    try {
      return new Intl.NumberFormat(this.locale(), {
        maximumFractionDigits: maxFraction,
        minimumFractionDigits: 0,
        useGrouping: true
      }).format(value);
    } catch (_) {
      return String(value);
    }
  }

  private formatTime(iso: string | undefined): string {
    if (!iso) return '';
    const ms = Date.parse(iso);
    if (!Number.isFinite(ms)) return iso;
    try {
      return new Intl.DateTimeFormat(this.locale(), {
        month: 'short',
        day: 'numeric',
        hour: '2-digit',
        minute: '2-digit'
      }).format(new Date(ms));
    } catch (_) {
      return iso;
    }
  }

  private datasetLabelKey(dataset: HealthHistoryDataset): string {
    if (dataset === 'intake') return 'health_history_tab_intake';
    if (dataset === 'strength') return 'health_history_tab_strength';
    return 'health_history_tab_samples';
  }

  private emptyLabelKey(dataset: HealthHistoryDataset): string {
    if (dataset === 'intake') return 'health_history_empty_intake';
    if (dataset === 'strength') return 'health_history_empty_strength';
    return 'health_history_empty_samples';
  }

  private showToast(message: string): void {
    try {
      this.getUIContext().getPromptAction().showToast({ message });
    } catch (_) {}
  }

  private async exportCurrent(): Promise<void> {
    if (!this.active || this.model.demo || this.history.exporting || this.savingExport) return;
    Haptics.tap();
    const rev = ++this.saveRevision;
    const scope = this.model.scope();
    this.savingExport = true;
    try {
      const exported = await this.history.exportDataset(this.history.dataset);
      if (!this.active || rev !== this.saveRevision || scope !== this.model.scope()) return;
      if (!exported) {
        if (this.history.exportError) this.showToast(tr(this.history.exportError));
        return;
      }
      const host = this.getUIContext().getHostContext() as common.UIAbilityContext | undefined;
      if (!host) {
        this.showToast(tr('health_history_export_failed'));
        return;
      }
      const saveOptions = new picker.DocumentSaveOptions();
      saveOptions.newFileNames = [exported.filename];
      const uris = await new picker.DocumentViewPicker(host).save(saveOptions);
      if (!this.active || rev !== this.saveRevision || scope !== this.model.scope()) return;
      if (!uris || uris.length === 0 || !uris[0]) return;
      const bytes = new util.TextEncoder().encodeInto(exported.ndjson);
      const file = await fileIo.open(uris[0], fileIo.OpenMode.READ_WRITE | fileIo.OpenMode.CREATE);
      let wrote = false;
      try {
        if (!this.active || rev !== this.saveRevision || scope !== this.model.scope()) return;
        await fileIo.truncate(file.fd, 0);
        if (!this.active || rev !== this.saveRevision || scope !== this.model.scope()) return;
        await fileIo.write(file.fd, bytes.buffer as ArrayBuffer);
        wrote = true;
      } finally {
        try { await fileIo.close(file.fd); } catch (err) {
          const code = err ? (err as Object as Record<string, Object>)['code'] : undefined;
          console.warn('cleanup:health_export_close', typeof code === 'number' ? code : 0);
        }
      }
      if (!wrote || !this.active || rev !== this.saveRevision || scope !== this.model.scope()) return;
      Haptics.success();
      this.showToast(tr('health_history_exported').replace('{name}', exported.filename));
    } catch (_) {
      if (this.active && rev === this.saveRevision) {
        this.showToast(tr('health_history_export_failed'));
      }
    } finally {
      if (rev === this.saveRevision) {
        this.savingExport = false;
      }
    }
  }

  private rowTitle(row: HealthHistoryRow): string {
    if (this.history.dataset === 'intake') {
      const entry = row as HealthIntakeHistoryRow;
      if (entry.kind === 'water') return tr('intake_water');
      if (entry.kind === 'protein') return tr('intake_protein');
      return entry.kind || tr('health_history_tab_intake');
    }
    if (this.history.dataset === 'strength') {
      const set = row as HealthStrengthHistoryRow;
      return set.exercise_name || set.exercise || tr('health_history_tab_strength');
    }
    const sample = row as HealthArchiveSampleHistoryRow;
    return formatHealthHistorySampleType(sample.type) || tr('health_history_tab_samples');
  }

  private rowDetail(row: HealthHistoryRow): string {
    if (this.history.dataset === 'intake') {
      const entry = row as HealthIntakeHistoryRow;
      const unit = entry.kind === 'water' ? tr('intake_ml') : entry.kind === 'protein' ? tr('intake_g') : '';
      const amount = this.formatNumber(entry.amount, 1) + (unit ? ' ' + unit : '');
      return entry.note ? amount + ' · ' + entry.note : amount;
    }
    if (this.history.dataset === 'strength') {
      const set = row as HealthStrengthHistoryRow;
      const base = tr('health_history_strength_set')
        .replace('{weight}', this.formatNumber(set.weight, 1))
        .replace('{reps}', String(set.reps));
      return set.warmup ? base + ' · ' + tr('health_history_warmup') : base;
    }
    const sample = row as HealthArchiveSampleHistoryRow;
    const valueText = sample.value_label ||
      (sample.value !== null && sample.value !== undefined
        ? this.formatNumber(sample.value, 2) + (sample.unit ? ' ' + sample.unit : '')
        : '');
    return [valueText, sample.source_name].filter((part: string) => part.length > 0).join(' · ');
  }

  private rowTimestamp(row: HealthHistoryRow): string {
    if (this.history.dataset === 'samples') {
      const sample = row as HealthArchiveSampleHistoryRow;
      return this.formatTime(sample.start || sample.received_at);
    }
    const entry = row as HealthIntakeHistoryRow | HealthStrengthHistoryRow;
    return this.formatTime(entry.at || entry.created_at);
  }

  private rowRemoved(row: HealthHistoryRow): boolean {
    if (this.history.dataset === 'samples') {
      const sample = row as HealthArchiveSampleHistoryRow;
      return sample.op === 'delete' || !!sample.deleted_at;
    }
    const entry = row as HealthIntakeHistoryRow | HealthStrengthHistoryRow;
    return !!entry.deleted_at;
  }

  @Builder datasetTab(tab: HealthHistoryDataset) {
    Button({ type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL }) {
      Text(tr(this.datasetLabelKey(tab)))
        .fontSize(Tokens.typeSize('caption', this.isCompact()))
        .minFontScale(Tokens.typeMinScale('caption'))
        .maxFontScale(Tokens.typeMaxScale('caption'))
        .fontWeight(this.history.dataset === tab ? FontWeight.Medium : FontWeight.Regular)
        .fontColor(this.history.dataset === tab ? Colors.onAction : Colors.ink)
        .maxLines(1)
        .textOverflow({ overflow: TextOverflow.Ellipsis })
    }
    .constraintSize({ minHeight: Tokens.controlBar })
    .padding({ left: Tokens.spaceM, right: Tokens.spaceM })
    .backgroundColor(this.history.dataset === tab ? Colors.healthRose : Colors.control)
    .accessibilitySelected(this.history.dataset === tab)
    .onClick(() => {
      Haptics.selection();
      this.history.selectDataset(tab).catch(() => {});
    })
    .id('health.history.tab.' + tab)
  }

  build() {
    if (!this.model.demo) {
      Column({ space: Tokens.gap }) {
        Row({ space: Tokens.gap }) {
          Column({ space: Tokens.spaceXxs }) {
            Text(tr('health_history_records_title'))
              .fontSize(Tokens.typeSize('cardTitle', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('cardTitle'))
              .maxFontScale(Tokens.typeMaxScale('cardTitle'))
              .fontWeight(600)
              .fontColor(Colors.ink)
              .width('100%')
            Text(tr('health_history_records_desc'))
              .fontSize(Tokens.typeSize('caption', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('caption'))
              .maxFontScale(Tokens.typeMaxScale('caption'))
              .fontColor(Colors.secondary)
              .width('100%')
          }
          .layoutWeight(1)
          .alignItems(HorizontalAlign.Start)

          Button(this.history.exporting || this.savingExport ? tr('health_history_exporting') : tr('health_history_export'),
            { type: ButtonType.Capsule, buttonStyle: ButtonStyleMode.NORMAL })
            .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('buttonSecondary'))
            .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
            .fontColor(Colors.ink)
            .backgroundColor(Colors.control)
            .constraintSize({ minHeight: Tokens.controlBar })
            .enabled(this.model.connected && !this.history.exporting && !this.savingExport)
            .onClick(() => { this.exportCurrent().catch(() => {}); })
            .id('health.history.export')
        }
        .width('100%')
        .alignItems(VerticalAlign.Center)

        Row({ space: Tokens.spaceS }) {
          ForEach(Array.from(HEALTH_HISTORY_DATASETS), (tab: HealthHistoryDataset) => {
            this.datasetTab(tab)
          }, (tab: HealthHistoryDataset) => tab)
        }
        .width('100%')

        if (this.history.loading && this.history.rows.length === 0) {
          Row() {
            LoadingProgress().width(20).height(20).color(Colors.secondary)
          }
          .width('100%')
          .justifyContent(FlexAlign.Center)
          .padding({ top: Tokens.spaceS, bottom: Tokens.spaceS })
        } else if (this.history.error && this.history.rows.length === 0) {
          Row({ space: Tokens.gap }) {
            Text(tr(this.history.error))
              .fontSize(Tokens.typeSize('secondary', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary)
              .layoutWeight(1)
            Button(tr('retry'), { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
              .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .constraintSize({ minHeight: Tokens.controlBar })
              .onClick(() => { Haptics.tap(); this.history.refresh().catch(() => {}); })
              .id('health.history.retry')
          }
          .width('100%')
          .alignItems(VerticalAlign.Center)
        } else if (this.history.rows.length === 0) {
          Text(tr(this.emptyLabelKey(this.history.dataset)))
            .fontSize(Tokens.typeSize('secondary', this.isCompact()))
            .minFontScale(Tokens.typeMinScale('secondary'))
            .maxFontScale(Tokens.typeMaxScale('secondary'))
            .fontColor(Colors.secondary)
            .width('100%')
            .id('health.history.empty')
        } else {
          Column({ space: Tokens.fine }) {
            ForEach(this.history.rows, (row: HealthHistoryRow, index: number) => {
              if (index > 0) {
                Divider().strokeWidth(Tokens.divider).color(Colors.divider)
              }
              Row({ space: Tokens.gap }) {
                Column({ space: Tokens.spaceXxs }) {
                  Row({ space: Tokens.spaceS }) {
                    Text(this.rowTitle(row))
                      .fontSize(Tokens.typeSize('bodyUi', this.isCompact()))
                      .minFontScale(Tokens.typeMinScale('bodyUi'))
                      .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                      .fontWeight(FontWeight.Medium)
                      .fontColor(Colors.ink)
                      .maxLines(1)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                      .flexShrink(1)
                    if (this.rowRemoved(row)) {
                      Text(tr('health_history_removed'))
                        .fontSize(Tokens.typeSize('label', this.isCompact()))
                        .minFontScale(Tokens.typeMinScale('label'))
                        .maxFontScale(Tokens.typeMaxScale('label'))
                        .fontColor(Colors.secondary)
                        .padding({ left: Tokens.spaceSm, right: Tokens.spaceSm, top: Tokens.spaceXxs, bottom: Tokens.spaceXxs })
                        .backgroundColor(Colors.control)
                        .borderRadius(Tokens.radiusBadge)
                    }
                  }
                  .width('100%')
                  if (this.rowDetail(row)) {
                    Text(this.rowDetail(row))
                      .fontSize(Tokens.typeSize('secondary', this.isCompact()))
                      .minFontScale(Tokens.typeMinScale('secondary'))
                      .maxFontScale(Tokens.typeMaxScale('secondary'))
                      .fontFeature(Tokens.tabularNumerals)
                      .fontColor(Colors.secondary)
                      .maxLines(2)
                      .textOverflow({ overflow: TextOverflow.Ellipsis })
                      .width('100%')
                  }
                }
                .layoutWeight(1)
                .alignItems(HorizontalAlign.Start)

                if (this.rowTimestamp(row)) {
                  Text(this.rowTimestamp(row))
                    .fontSize(Tokens.typeSize('label', this.isCompact()))
                    .minFontScale(Tokens.typeMinScale('label'))
                    .maxFontScale(Tokens.typeMaxScale('label'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontColor(Colors.secondary)
                    .maxLines(1)
                }
              }
              .width('100%')
              .constraintSize({ minHeight: Tokens.touch })
              .padding({ top: Tokens.spaceXs, bottom: Tokens.spaceXs })
              .alignItems(VerticalAlign.Center)
            }, (row: HealthHistoryRow) => this.history.dataset + ':' + healthHistoryRowKey(this.history.dataset, row))
          }
          .width('100%')
          .id('health.history.list.' + this.history.dataset)

          if (this.history.loadMoreError) {
            Text(tr(this.history.loadMoreError))
              .fontSize(Tokens.typeSize('secondary', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.danger)
              .width('100%')
          }

          if (this.history.hasMore) {
            Button(this.history.loadingMore ? tr('health_history_loading_more') : tr('health_history_load_more'),
              { type: ButtonType.Normal, buttonStyle: ButtonStyleMode.TEXTUAL })
              .fontSize(Tokens.typeSize('buttonSecondary', this.isCompact()))
              .minFontScale(Tokens.typeMinScale('buttonSecondary'))
              .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
              .fontColor(Colors.link)
              .width('100%')
              .constraintSize({ minHeight: Tokens.controlBar })
              .enabled(!this.history.loadingMore)
              .onClick(() => { Haptics.tap(); this.history.loadMore().catch(() => {}); })
              .id('health.history.load_more')
          }
        }
      }
      .width('100%')
      .alignItems(HorizontalAlign.Start)
      .padding({ left: 20, right: 20, top: 16, bottom: 16 })
      .backgroundColor(Colors.surface)
      .borderRadius(Tokens.radiusPanel)
      .border({ width: PhoneStyle.surfaceEdgeWidth(0.5), color: PhoneStyle.cardBorder(this.env.dark), radius: Tokens.radiusPanel })
      .shadow(PhoneStyle.cardElevation(this.env.dark))
      .id('health.readonly.history')
    }
  }
}
