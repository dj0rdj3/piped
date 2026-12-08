export const accentColors = [
  { value: 'lime', label: 'Lime' },
  { value: 'emerald', label: 'Emerald' },
  { value: 'sky', label: 'Sky' },
  { value: 'violet', label: 'Violet' },
  { value: 'rose', label: 'Rose' },
  { value: 'amber', label: 'Amber' },
];

export function resolveAccentColor(value: string | undefined) {
  return accentColors.some((color) => color.value === value) ? value : 'lime';
}
