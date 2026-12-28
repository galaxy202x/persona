import type { CustomColors, CustomTheme } from '@kit.ArkUI';
import { DeviceLook } from '../models/DeviceLook';
import { deviceLookAccentText, deviceLookIconAccent, deviceLookQuoteInk } from '../core/DeviceLook';

const THEME_CACHE_LIMIT: number = 64;
const lookThemeCache: Map<string, CustomTheme> = new Map();
const messageThemeCache: Map<string, CustomTheme> = new Map();
let cachedSystemTheme: CustomTheme | undefined = undefined;

function putBoundedTheme(cache: Map<string, CustomTheme>, key: string, theme: CustomTheme): CustomTheme {
  if (cache.size >= THEME_CACHE_LIMIT) {
    const oldest = cache.keys().next();
    if (!oldest.done) cache.delete(oldest.value);
  }
  cache.set(key, theme);
  return theme;
}

/** Scope tokens follow the native application configuration, including explicit appearance overrides. */
export function nativeLookTheme(look: DeviceLook, style: string, dark: boolean = false): CustomTheme {
  const palette = look.palette(style);
  const current = dark ? palette.dark : palette.light;
  const accentId = look.accentId || '';
  const key = `${accentId}|${style}|${dark ? 1 : 0}|${palette.light.brand}|${palette.light.emphasize}|${palette.dark.brand}|${palette.dark.emphasize}`;
  const hit: CustomTheme | undefined = lookThemeCache.get(key);
  if (hit) return hit;
  return putBoundedTheme(lookThemeCache, key, {
    colors: { brand: current.brand, fontEmphasize: current.emphasize, iconEmphasize: deviceLookIconAccent(look.accentId,style,dark,current),
      compBackgroundEmphasize: current.brand, fontOnPrimary: deviceLookAccentText(current.brand), iconOnPrimary: deviceLookAccentText(current.brand) },
    darkColors: { brand: palette.dark.brand, fontEmphasize: palette.dark.emphasize, iconEmphasize: deviceLookIconAccent(look.accentId,style,true,palette.dark),
      compBackgroundEmphasize: palette.dark.brand, fontOnPrimary: deviceLookAccentText(palette.dark.brand), iconOnPrimary: deviceLookAccentText(palette.dark.brand) }
  });
}

/**
 * ArkUI's own values for the tokens a brand colour sets (`ArkSystemColors`). The app's look is ArkUI's default theme
 * (#30971), and every WithTheme builds on the default theme, so a scope that should show the system emphasis pins
 * these explicitly instead of inheriting the app's accent.
 */
export function systemEmphasisColors(): CustomColors {
  return {
    brand: $r('sys.color.brand'), fontEmphasize: $r('sys.color.font_emphasize'), fontOnPrimary: $r('sys.color.font_on_primary'),
    iconEmphasize: $r('sys.color.icon_emphasize'), iconSubEmphasize: $r('sys.color.icon_sub_emphasize'), iconOnPrimary: $r('sys.color.icon_on_primary'),
    backgroundEmphasize: $r('sys.color.background_emphasize'), compBackgroundEmphasize: $r('sys.color.comp_background_emphasize'),
    compEmphasizeSecondary: $r('sys.color.comp_emphasize_secondary'), compEmphasizeTertiary: $r('sys.color.comp_emphasize_tertiary'),
    interactiveFocus: $r('sys.color.interactive_focus'), interactiveActive: $r('sys.color.interactive_active')
  };
}

/** The system theme, for content the app's look has never applied to. */
export function systemLookTheme(): CustomTheme {
  if (!cachedSystemTheme) {
    cachedSystemTheme = { colors: systemEmphasisColors(), darkColors: systemEmphasisColors() };
  }
  return cachedSystemTheme;
}

export function nativeMessageTheme(look: DeviceLook, style: string, own: boolean, dark: boolean = false): CustomTheme {
  if (!own) return systemLookTheme();
  const palette = look.palette(style);
  const current = dark ? palette.dark : palette.light;
  const key = `${dark ? 1 : 0}|${current.userBubble}|${current.userBubbleText}|${palette.dark.userBubble}|${palette.dark.userBubbleText}`;
  const hit: CustomTheme | undefined = messageThemeCache.get(key);
  if (hit) return hit;
  const colors = systemEmphasisColors();
  colors.compBackgroundPrimary = current.userBubble; colors.fontPrimary = current.userBubbleText;
  colors.compBackgroundSecondary = current.userBubble; colors.compBackgroundTertiary = current.userBubble;
  colors.fontSecondary = deviceLookQuoteInk(current); colors.fontEmphasize = current.userBubbleText;
  const darkColors = systemEmphasisColors();
  darkColors.compBackgroundPrimary = palette.dark.userBubble; darkColors.fontPrimary = palette.dark.userBubbleText;
  darkColors.compBackgroundSecondary = palette.dark.userBubble; darkColors.compBackgroundTertiary = palette.dark.userBubble;
  darkColors.fontSecondary = deviceLookQuoteInk(palette.dark); darkColors.fontEmphasize = palette.dark.userBubbleText;
  return putBoundedTheme(messageThemeCache, key, { colors, darkColors });
}

export function clearLookThemeCachesForTest(): void {
  lookThemeCache.clear();
  messageThemeCache.clear();
  cachedSystemTheme = undefined;
}
