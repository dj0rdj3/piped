// This is an allowlist of inert presentation and form elements, not an HTML
// sanitizer. Package markup is never inserted into the real DOM as HTML.
const elements = new Set(
  (
    'a abbr article aside b blockquote br button caption circle clipPath code col colgroup ' +
    'dd defs details div dl dt ellipse em fieldset figcaption figure footer form g ' +
    'h1 h2 h3 h4 h5 h6 header hr i img input label legend li line linearGradient main ' +
    'mark nav ol optgroup option p path polygon polyline pre progress radialGradient ' +
    'rect s section select small span stop strong style sub summary sup svg table ' +
    'tbody td text textarea th thead time tr tspan u ul'
  ).split(' '),
);
const attributes = new Set(
  (
    'id class title role lang dir style name type value checked selected disabled required ' +
    'multiple readonly placeholder min max step minlength maxlength rows cols size for ' +
    'colspan rowspan scope open width height viewBox preserveAspectRatio d x y x1 x2 y1 y2 ' +
    'cx cy r rx ry points fill stroke stroke-width opacity transform offset stop-color ' +
    'stop-opacity clip-path fill-rule stroke-linecap stroke-linejoin text-anchor alt'
  ).split(' '),
);

export const remoteEvents = [
  'click',
  'input',
  'change',
  'keydown',
  'keyup',
  'submit',
  'focusin',
  'focusout',
] as const;

export function presentationElement(name: string) {
  return elements.has(name);
}

export function presentationAttributes(name: string, values: Record<string, unknown>) {
  const safe: Record<string, string | number | boolean> = Object.create(null);
  for (const [attribute, value] of Object.entries(values)) {
    if (
      !attributes.has(attribute) &&
      !/^aria-[a-z-]+$/.test(attribute) &&
      !/^data-[a-z][a-z0-9-]*$/.test(attribute)
    ) {
      // Only raster data images may load. No URLs, navigation, resource hints,
      // executable attributes, custom element constructors or DOM properties.
      if (
        name === 'img' &&
        attribute === 'src' &&
        typeof value === 'string' &&
        /^data:image\/(?:png|jpeg|gif|webp|avif|bmp);base64,[A-Za-z0-9+/=]+$/.test(value)
      ) {
        safe.src = value;
      }
      continue;
    }
    if (
      (typeof value !== 'string' && typeof value !== 'number' && typeof value !== 'boolean') ||
      (typeof value === 'number' && !Number.isFinite(value)) ||
      (typeof value === 'string' && value.length > 65536) ||
      (name === 'input' &&
        attribute === 'type' &&
        !/^(text|password|number|checkbox|radio|date|time|datetime-local|month|week|email|tel|url|search|range|color|button|submit|reset|hidden)$/.test(
          String(value),
        ))
    ) {
      continue;
    }
    safe[attribute] = value;
  }
  return safe;
}

// Structured-clone messages can contain cycles and very deep objects. Bound
// traversal before interpreting a worker packet or handing it to a library.
export function boundedViewPacket(value: unknown, limit = 2 * 1024 * 1024) {
  const pending: { value: unknown; depth: number }[] = [{ value, depth: 0 }];
  const seen = new Set<object>();
  while (pending.length) {
    const entry = pending.pop()!;
    limit -= 16;
    if (limit < 0 || entry.depth > 64) {
      return false;
    }
    if (typeof entry.value === 'string') {
      limit -= entry.value.length * 2;
    } else if (entry.value && typeof entry.value === 'object') {
      const prototype = Object.getPrototypeOf(entry.value);
      if (!Array.isArray(entry.value) && prototype !== Object.prototype && prototype !== null) {
        return false;
      }
      if (seen.has(entry.value)) {
        return false;
      }
      seen.add(entry.value);
      for (const [key, child] of Object.entries(entry.value)) {
        limit -= key.length * 2;
        if (limit < 0 || pending.length >= 8192) {
          return false;
        }
        pending.push({ value: child, depth: entry.depth + 1 });
      }
    } else if (
      entry.value !== null &&
      !['undefined', 'boolean', 'number'].includes(typeof entry.value)
    ) {
      return false;
    }
  }
  return limit >= 0;
}
