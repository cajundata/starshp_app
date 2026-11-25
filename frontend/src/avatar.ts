const SHAPE_PATHS: Record<string, string> = {
  circle: '<circle cx="12" cy="12" r="10"/>',
  blob: '<path d="M4 12c0-5 3-9 8-9s8 4 8 9-3 8-8 8-8-4-8-8z"/>',
  square: '<rect x="3" y="3" width="18" height="18" rx="4"/>',
  triangle: '<path d="M12 3 21 20 3 20z"/>',
  hexagon: '<path d="M12 2 20.5 7v10L12 22 3.5 17V7z"/>',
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
