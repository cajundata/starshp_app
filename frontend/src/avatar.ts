const SHAPE_PATHS: Record<string, string> = {
  circle: '<circle cx="12" cy="12" r="10"/>',
  blob: '<path d="M4 12c0-5 3-9 8-9s8 4 8 9-3 8-8 8-8-4-8-8z"/>',
  square: '<rect x="3" y="3" width="18" height="18" rx="4"/>',
  triangle: '<path d="M12 3 21 20 3 20z"/>',
  hexagon: '<path d="M12 2 20.5 7v10L12 22 3.5 17V7z"/>',
  // Authored on a 256x256 icon grid; every other shape here is drawn
  // directly in the 0-24 viewBox renderAvatar uses, so this one is scaled
  // down (24/256 = 0.09375) to match instead of being redrawn by hand.
  sm_flower: '<g transform="scale(0.09375)"><path d="M 192 0 C 227.346 0 256 28.654 256 64 C 256 99.346 227.346 128 192 128 C 227.346 128 256 156.654 256 192 C 256 227.346 227.346 256 192 256 C 156.654 256 128 227.346 128 192 C 128 227.346 99.346 256 64 256 C 28.654 256 0 227.346 0 192 C 0 156.654 28.654 128 64 128 C 28.654 128 0 99.346 0 64 C 0 28.654 28.654 0 64 0 C 99.346 0 128 28.654 128 64 C 128 28.654 156.654 0 192 0 Z"/></g>',
}

// renderAvatar returns a static inline-SVG avatar: a fixed shape filled with
// `color`, with two simple eye dots. Unknown shapes fall back to "circle" so
// a persona whose file somehow slipped past validation still renders
// something rather than breaking the bubble/rail layout.
export function renderAvatar(shape: string, color: string, size: number): string {
  const path = SHAPE_PATHS[shape] || SHAPE_PATHS.circle
  return `<svg width="${size}" height="${size}" viewBox="0 0 24 24" fill="${color}" xmlns="http://www.w3.org/2000/svg">` +
    path +
    `<circle cx="9" cy="12" r="1.3" fill="#16161a"/><circle cx="15" cy="12" r="1.3" fill="#16161a"/>` +
    `</svg>`
}
