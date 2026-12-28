import { IconActions } from '../design/IconActions';
import { ClientModel } from '../models/ClientModel';
import { HttpFailure } from '../platform/HubTransport';
import { HubRepository, segment } from '../models/HubRepository';
import { ResourceRow, Wire } from '../models/Wire';
import { Tokens } from '../design/Tokens';
import { Colors } from '../design/Colors';
import { ButtonStyles, SelectStyles } from '../design/Controls';
import { tr } from '../design/Strings';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

const KNOWLEDGE_KINDS: string[] = ['projects', 'chats', 'people', 'docs', 'meetings', 'events', 'recordings'];

@ComponentV2
export struct ContextPicker {
  @Require @Param model: ClientModel;
  @Require @Param kind: string;
  @Param active: boolean = true;
  @Event onSelect: (row: ResourceRow) => void = () => {};
  @Event onRetired: () => void = () => {};
  @Local private env: NativeEnvironment = nativeEnvironment;
  @Local rows: ResourceRow[] = [];
  @Local query: string = '';
  @Local loading: boolean = true;
  @Local failed: boolean = false;
  @Local errorKey: string = 'failed';
  @Local knowledgeKind: string = 'projects';
  private queryTimer: number = -1;
  private revision: number = 0;
  private target: string = '';
  private scope: string = '';
  private generation: number = 0;
  private boundModel: ClientModel | undefined;
  private boundKind: string = '';
  private repository: HubRepository | undefined;
  private mounted: boolean = false;
  private retired: boolean = false;

  aboutToAppear(): void {
    this.mounted = true; this.retired = false;
    this.boundModel = this.model; this.boundKind = this.kind;
    this.target = this.model.target(); this.scope = this.model.scope(); this.generation = this.model.connectionGeneration();
    try { this.repository = this.model.repo(); void this.load(); }
    catch (_) { this.mounted = false; this.retired = true; this.loading = false; this.onRetired(); }
  }
  aboutToDisappear(): void {
    this.mounted = false; this.revision++; this.loading = false;
    if (this.queryTimer !== -1) { clearTimeout(this.queryTimer); this.queryTimer = -1; }
  }
  @Monitor('active', 'model', 'kind', 'model.profile', 'model.selected', 'model.connected') ownerChanged(): void {
    if (!this.mounted) return;
    if (!this.current()) {
      this.revision++;
      if (this.queryTimer !== -1) { clearTimeout(this.queryTimer); this.queryTimer = -1; }
      this.loading = false;
      this.rows = [];
      if (!this.retired) {
        this.retired = true;
        this.onRetired();
      }
    }
  }
  private current(): boolean {
    return this.mounted && !this.retired && this.active && this.model.connected &&
      (!this.boundModel || this.model === this.boundModel) &&
      (!this.boundKind || this.kind === this.boundKind) &&
      this.model.owns(this.generation, this.scope) &&
      this.model.target() === this.target && this.sameRepository();
  }
  private sameRepository(): boolean { try { return this.model.repo() === this.repository; } catch (_) { return false; } }
  private async load(): Promise<void> {
    const repository = this.repository, revision = ++this.revision;
    if (!repository || !this.current()) { this.loading = false; return; }
    const expectedManager = this.model.profile.manager, expectedGroup = this.model.profile.id;
    this.loading = true; this.failed = false;
    try {
      const rows = this.kind === 'todo' ? await repository.todos() : this.kind === 'knowledge' ? await this.loadKnowledge(repository, revision) : await repository.inbox();
      if (!this.current() || revision !== this.revision) return;
      this.rows = rows.filter((row: ResourceRow) => row.manager === expectedManager && (!row.group || row.group === expectedGroup));
    } catch (error) { if (this.current() && revision === this.revision) { this.failed = true; this.errorKey = error instanceof HttpFailure && error.status === 403 ? 'permission_denied' : 'failed'; } }
    finally { if (revision === this.revision) this.loading = false; }
  }
  private knowledgeOptions(): SelectOption[] { return KNOWLEDGE_KINDS.map((kind: string): SelectOption => ({ value: tr('knowledge_kind_' + kind) })); }
  private async loadKnowledge(repository: HubRepository, revision: number = this.revision): Promise<ResourceRow[]> {
    const query = this.query.trim(), selectedKind = this.knowledgeKind, defaultManager = this.model.profile.manager;
    if (!query) return repository.knowledge(selectedKind);
    const admit = (): boolean => this.current() && revision === this.revision;
    const result = await repository.call('/api/v1/kb-search?q=' + segment(query) + '&results=1', 'GET', {}, '', admit);
    return Wire.rows(result, 'results').map((hit: Record<string, Object>) => {
      const data = Wire.object(hit, 'entry'), row = ResourceRow.from(data, 'knowledge');
      row.path = Wire.text(data, 'kind'); row.manager = Wire.text(data, 'manager', defaultManager);
      return row;
    }).filter((row: ResourceRow) => !!row.id && KNOWLEDGE_KINDS.includes(row.path));
  }
  private queryChanged(value: string): void {
    this.query = value;
    if (this.kind !== 'knowledge') return;
    const rev = ++this.revision;
    if (this.queryTimer !== -1) { clearTimeout(this.queryTimer); this.queryTimer = -1; }
    this.queryTimer = setTimeout(() => {
      this.queryTimer = -1;
      if (rev !== this.revision) return;
      if (this.current()) void this.load();
      else this.loading = false;
    }, 250);
  }
  private selectKnowledgeKind(index: number): void {
    const nextKind = KNOWLEDGE_KINDS[index];
    if (!nextKind) return;
    this.knowledgeKind = nextKind;
    if (this.queryTimer !== -1) { clearTimeout(this.queryTimer); this.queryTimer = -1; }
    void this.load();
  }
  private visibleRows(): ResourceRow[] {
    const query = this.kind === 'knowledge' ? '' : this.query.trim().toLocaleLowerCase();
    return this.rows.filter((row: ResourceRow) => !query || (row.title + ' ' + row.detail).toLocaleLowerCase().includes(query));
  }
  build() {
    Column({ space: Tokens.gap }) {
      Search({ value: this.query, placeholder: tr('search') }).onChange((value: string) => this.queryChanged(value))
        .textFont({ size: Tokens.typeSize('bodyUi', this.env.isCompactSlab) })
        .placeholderFont({ size: Tokens.cappedFontVp('bodyUi', this.env.fontScale, this.env.isCompactSlab) })
        .minFontScale(Tokens.typeMinScale('bodyUi'))
        .maxFontScale(Tokens.typeMaxScale('bodyUi'))
        .margin({ left: Tokens.page, right: Tokens.page }).id('context.search')
      if (this.kind === 'knowledge' && !this.query.trim()) Select(this.knowledgeOptions()).attributeModifier(SelectStyles.inline).selected(KNOWLEDGE_KINDS.indexOf(this.knowledgeKind)).value(tr('knowledge_kind_' + this.knowledgeKind)).onSelect((index: number) => { this.selectKnowledgeKind(index); }).margin({ left: Tokens.page, right: Tokens.page })
      if (this.loading) LoadingProgress().width(Tokens.touch).height(Tokens.touch)
      else if (this.failed) {
        Text(tr(this.errorKey))
          .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontColor(Colors.secondary).padding(Tokens.page)
        if (this.errorKey !== 'permission_denied') Button({ type: ButtonType.Circle }) { SymbolGlyph(IconActions.symbol('retry')).fontSize(Tokens.symbolFont).fontColor([IconActions.color('retry', false)]) }.attributeModifier(ButtonStyles.icon).accessibilityText(tr('retry')).bindTips(tr('retry')).onClick(() => this.load()).id('context.retry')
      }
      else {
        List() {
          if (!this.visibleRows().length) ListItem() {
            Text(tr(this.query ? 'no_results' : 'empty'))
              .fontSize(Tokens.typeSize('secondary', this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontColor(Colors.secondary).padding(Tokens.page)
          }
          ForEach(this.visibleRows(), (row: ResourceRow) => {
            ListItem() {
              Text(row.title || row.id)
                .fontSize(Tokens.typeSize('bodyUi', this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('bodyUi'))
                .maxFontScale(Tokens.typeMaxScale('bodyUi'))
                .fontColor(Colors.ink).padding(Tokens.page).constraintSize({ minHeight: Tokens.touch }).width('100%')
            }
              .onClick(() => { if (this.current()) this.onSelect(row); }).id('context.' + row.kind + '.' + row.path + '.' + row.id)
          }, (row: ResourceRow) => row.key() + '|' + row.path)
        }.layoutWeight(1).width('100%')
      }
    }.width('100%').height('100%')
  }
}
