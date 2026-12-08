import type { InjectionKey, Ref } from 'vue';
import type { UserSettings } from '../../lib/contracts.d.ts';
export const userSettingsKey: InjectionKey<Ref<UserSettings>> = Symbol('user-settings');

export const defaultSettings: Readonly<UserSettings> = Object.freeze({
  accent_color: 'lime',
  terminal_font: 'system',
  terminal_font_size: 12,
});

export const terminalFonts = [
  { value: 'system', label: 'System monospace', family: 'ui-monospace, monospace' },
  { value: 'dejavu', label: 'DejaVu Sans Mono', family: '"DejaVu Sans Mono", monospace' },
  { value: 'liberation', label: 'Liberation Mono', family: '"Liberation Mono", monospace' },
  { value: 'menlo', label: 'Menlo', family: 'Menlo, monospace' },
  { value: 'consolas', label: 'Consolas', family: 'Consolas, monospace' },
  { value: 'courier', label: 'Courier New', family: '"Courier New", monospace' },
];

export function terminalStyle(settings: UserSettings = defaultSettings) {
  const font =
    terminalFonts.find((font) => font.value === settings.terminal_font) ?? terminalFonts[0];
  const size = settings.terminal_font_size;
  return {
    fontFamily: font.family,
    fontSize: `${Number.isInteger(size) && size >= 10 && size <= 32 ? size : 12}px`,
  };
}
