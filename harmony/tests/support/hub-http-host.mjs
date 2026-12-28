import { randomUUID } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './arkts-import.mjs';

// Only the Harmony kits are substituted. The feed, ledger, mutation journal,
// repository, transport policy and native request/response processing are real.
const exportsByKit = {
  '@kit.AbilityKit': ['bundleManager', 'common'], '@kit.BasicServicesKit': ['deviceInfo'],
  '@kit.LocalizationKit': ['i18n'], '@kit.PerformanceAnalysisKit': ['hilog'], '@kit.ArkData': ['relationalStore'],
  '@kit.CryptoArchitectureKit': ['cryptoFramework'], '@kit.DeviceCertificateKit': ['cert'],
  '@kit.NetworkKit': ['connection', 'socket'], '@kit.RemoteCommunicationKit': ['rcp'], '@kit.ArkTS': ['url', 'util']
};
export const rcp = { Request: class { constructor(target, method, headers, body) { Object.assign(this, {target, method, headers, body}); } } };
globalThis.hubHttpKits = { rcp, url: {URL: {parseURL: input => new URL(input)}},
  i18n: {getSystemLanguage: () => 'en-US'}, hilog: {error() {}},
  bundleManager: {BundleFlag: {GET_BUNDLE_INFO_DEFAULT: 0}, getBundleInfoForSelfSync: () => ({versionName: '1', versionCode: 1})}, deviceInfo: {},
  util: {generateRandomUUID: randomUUID, TextEncoder: class { encodeInto(text) { return new TextEncoder().encode(text); } },
    TextDecoder: {create: (encoding, options) => ({decodeToString: bytes => new TextDecoder(encoding, options).decode(bytes)})}}
};
registerHooks({
  resolve(specifier, context, next) {
    if (specifier in exportsByKit || specifier === 'libpersona_screen_video.so') return {url: 'http-kits:' + specifier, shortCircuit: true};
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('http-kits:')) return {format: 'module', shortCircuit: true, source:
      exportsByKit[url.slice(10)]?.map(k => `export const ${k} = globalThis.hubHttpKits.${k};`).join('\n') || 'export default undefined;'};
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return {format: 'module', source: stripTypeScriptTypes(source, {mode: 'transform'}), shortCircuit: true};
  }
});
