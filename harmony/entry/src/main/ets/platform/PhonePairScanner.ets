import { customScan, scanBarcode, scanCore } from '@kit.ScanKit';
import type { common } from '@kit.AbilityKit';
import type { BusinessError } from '@kit.BasicServicesKit';
import { hilog } from '@kit.PerformanceAnalysisKit';
import { Pairing } from './Pairing';

export function classifyUnrecognizedPairQr(rawValue: string): string {
  const trimmed = (rawValue || '').trim().toLowerCase();
  if (trimmed.startsWith('persona://link') || trimmed.startsWith('jarvis://link')) {
    return 'phone_pair_computer_link';
  }
  return 'phone_pair_qr_unrecognized';
}

function errorCodeOf(error: Object | undefined | null): number {
  const code = (error as BusinessError | undefined)?.code;
  return typeof code === 'number' ? code : 0;
}

// Scan Kit owns one camera stream. Serialize customScan and system UI scanner access so they never contend.
export class PhonePairScanner {
  private generation: number = 0;
  private initialized: boolean = false;
  private systemScanActive: boolean = false;
  private pending: Promise<void> = Promise.resolve();

  start(
    surface: customScan.ViewControl,
    onCode: (value: string) => void,
    unavailable: (code?: number) => void,
    onInvalid?: (reasonKey: string) => void
  ): number {
    if (this.systemScanActive) return 0;
    const generation = ++this.generation;
    this.pending = this.pending.then(async (): Promise<void> => {
      if (this.systemScanActive) return;
      await this.release();
      if (generation !== this.generation || this.systemScanActive) return;
      const failed = (code: number = 0): void => {
        if (generation !== this.generation) return;
        this.stop(generation);
        unavailable(code);
      };
      try {
        customScan.init({ scanTypes: [scanCore.ScanType.QR_CODE], enableMultiMode: false, enableAlbum: false });
        this.initialized = true;
        customScan.start(surface, (error: BusinessError, results: scanBarcode.ScanResult[]): void => {
          if (generation !== this.generation) return;
          if (error) {
            const errCode = errorCodeOf(error);
            hilog.error(0x0000, 'PersonaPair', 'customScan callback error code=%{public}d', errCode);
            failed(errCode);
            return;
          }
          const items = Array.isArray(results) ? results : [];
          const values = Array.from(new Set<string>(
            items.map((result: scanBarcode.ScanResult) => result.originalValue).filter((v: string) => !!v)
          ));
          try {
            if (values.length !== 1) throw new Error('invalid_pairing');
            Pairing.parse(values[0]);
          } catch (_) {
            if (values.length >= 1) {
              onInvalid?.(values.length === 1 ? classifyUnrecognizedPairQr(values[0]) : 'phone_pair_qr_unrecognized');
            }
            try {
              customScan.rescan();
            } catch (rescanErr) {
              const errCode = errorCodeOf(rescanErr as Object);
              hilog.error(0x0000, 'PersonaPair', 'customScan rescan error code=%{public}d', errCode);
              failed(errCode);
            }
            return;
          }
          this.stop(generation);
          onCode(values[0]);
        });
      } catch (startErr) {
        const errCode = errorCodeOf(startErr as Object);
        hilog.error(0x0000, 'PersonaPair', 'customScan start error code=%{public}d', errCode);
        failed(errCode);
      }
    });
    return generation;
  }

  async scanWithSystemUI(context: common.UIAbilityContext): Promise<string> {
    const generation = ++this.generation;
    this.pending = this.pending.then(() => this.release());
    await this.pending;
    if (generation !== this.generation) return '';
    this.systemScanActive = true;
    try {
      const result = await scanBarcode.startScanForResult(context, {
        scanTypes: [scanCore.ScanType.QR_CODE],
        enableMultiMode: false,
        enableAlbum: true
      });
      return (result?.originalValue || '').trim();
    } catch (scanErr) {
      const errCode = errorCodeOf(scanErr as Object);
      if (errCode !== 13900012 && errCode !== 1000500002) {
        hilog.error(0x0000, 'PersonaPair', 'startScanForResult error code=%{public}d', errCode);
      }
      throw scanErr as Error;
    } finally {
      this.systemScanActive = false;
    }
  }

  stop(generation: number): void {
    if (generation !== this.generation) return;
    this.generation++;
    this.pending = this.pending.then(() => this.release());
  }

  private async release(): Promise<void> {
    if (!this.initialized) return;
    this.initialized = false;
    try {
      await customScan.stop();
    } catch (stopErr) {
      const errCode = errorCodeOf(stopErr as Object);
      if (errCode && errCode !== 1000500001) {
        hilog.error(0x0000, 'PersonaPair', 'customScan stop error code=%{public}d', errCode);
      }
    }
    try {
      await customScan.release();
    } catch (releaseErr) {
      const errCode = errorCodeOf(releaseErr as Object);
      if (errCode && errCode !== 1000500001) {
        hilog.error(0x0000, 'PersonaPair', 'customScan release error code=%{public}d', errCode);
      }
    }
  }
}

export const phonePairScanner: PhonePairScanner = new PhonePairScanner();
