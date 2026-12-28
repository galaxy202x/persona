/** A task owns one busy indicator. Network and route checks decide what may
 * publish. The task's ticket independently decides who may release its slot.
 * Start a new ticket only after admission. Invalidate on teardown or rebind.
 */
export class OperationTicket {
  readonly sequence: number;
  constructor(sequence: number) { this.sequence = sequence; }
}

export class OperationSlot {
  private sequence: number = 0;
  private active?: OperationTicket;
  private readonly changed?: (busy: boolean) => void;

  constructor(changed?: (busy: boolean) => void) { this.changed = changed; }

  get busy(): boolean { return this.active !== undefined; }

  begin(): OperationTicket {
    const ticket = new OperationTicket(++this.sequence);
    const idle = !this.active;
    this.active = ticket;
    if (idle) this.changed?.(true);
    return ticket;
  }

  owns(ticket: OperationTicket): boolean { return this.active === ticket; }

  finish(ticket: OperationTicket): boolean {
    if (!this.owns(ticket)) return false;
    this.invalidate();
    return true;
  }

  invalidate(): void {
    if (!this.active) return;
    this.active = undefined;
    this.changed?.(false);
  }
}
