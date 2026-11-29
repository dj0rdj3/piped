import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import { accentColors } from './accent-colors.js';

function luminance(hex) {
  const channels = [1, 3, 5].map((offset) => {
    const value = Number.parseInt(hex.slice(offset, offset + 2), 16) / 255;
    return value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
  });
  return channels[0] * 0.2126 + channels[1] * 0.7152 + channels[2] * 0.0722;
}

function contrast(first, second) {
  const values = [luminance(first), luminance(second)].sort((a, b) => a - b);
  return (values[1] + 0.05) / (values[0] + 0.05);
}

test('all accent presets keep button and navigation text legible and focus visible in both schemes', async () => {
  const css = await readFile(new URL('../../style.css', import.meta.url), 'utf8');
  const foreground = css.match(/--color-accent-foreground:\s*(#[a-f0-9]{6})/)[1];
  for (const color of accentColors) {
    const block = css.match(new RegExp(`\\[data-accent='${color.value}'\\]\\s*\\{([^}]+)\\}`))[1];
    for (const mode of [0, 1]) {
      function token(name) {
        const value = block.match(new RegExp(`--color-${name}:\\s*([^;]+);`))[1];
        const colors = value.match(/#[a-f0-9]{6}/g);
        return colors[value.startsWith('light-dark') ? mode : 0];
      }
      const backgrounds = mode
        ? ['#101010', '#181818', '#202020', '#292929']
        : ['#f7f7f7', '#ffffff', '#f2f2f2', '#eaeaea'];
      for (const background of backgrounds) {
        assert.ok(
          contrast(token('accent-text'), background) >= 4.5,
          `${color.value}: text in mode ${mode}`,
        );
        assert.ok(
          contrast(token('focus'), background) >= 3,
          `${color.value}: focus in mode ${mode}`,
        );
      }
      for (const state of ['accent', 'accent-hover']) {
        assert.ok(
          contrast(foreground, token(state)) >= 4.5,
          `${color.value}: ${state} text in mode ${mode}`,
        );
      }
    }
  }
});
