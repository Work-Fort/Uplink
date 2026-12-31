// SPDX-License-Identifier: Apache-2.0
const SVG = 'http://www.w3.org/2000/svg';

const PATHS = {
  inbox: ['M22 12h-6l-2 3h-4l-2-3H2', 'M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z'],
  sent: ['m22 2-7 20-4-9-9-4z', 'M22 2 11 13'],
  drafts: ['M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7z', 'M14 2v5h6M8 13h8M8 17h5'],
  review: ['M3 12a9 9 0 1 0 18 0 9 9 0 1 0-18 0', 'm8.5 12 2.5 2.5 4.5-5'],
  archive: ['M3 4h18a1 1 0 0 1 1 1v3a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1z', 'M4 9v9a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V9M10 13h4'],
  trash: ['M3 6h18M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2'],
  quarantine: ['M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z'],
  checks: ['M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z', 'm9 12 2 2 4-4'],
  settings: ['M4 6h9M17 6h3M4 12h3M11 12h9M4 18h11M19 18h1', 'M13 6a2 2 0 1 0 4 0 2 2 0 1 0-4 0', 'M7 12a2 2 0 1 0 4 0 2 2 0 1 0-4 0', 'M15 18a2 2 0 1 0 4 0 2 2 0 1 0-4 0'],
  star: ['m12 2.5 2.95 5.98 6.6.96-4.78 4.65 1.13 6.57L12 17.56l-5.9 3.1 1.13-6.57L2.45 9.44l6.6-.96z'],
  clip: ['m21.4 11.05-9.19 9.19a6 6 0 0 1-8.49-8.49l8.57-8.57A4 4 0 1 1 18 8.84l-8.59 8.57a2 2 0 0 1-2.83-2.83l8.49-8.48'],
  close: ['M18 6 6 18M6 6l12 12'],
  back: ['M19 12H5', 'm12 19-7-7 7-7'],
  down: ['m6 9 6 6 6-6'],
  menu: ['M4 6h16M4 12h16M4 18h16'],
  reply: ['m9 17-5-5 5-5', 'M20 18v-2a4 4 0 0 0-4-4H4'],
  compose: ['M12 3H5a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h14a2 2 0 0 0 2-2v-7', 'M18.4 2.6a2.1 2.1 0 0 1 3 3L12 15l-4 1 1-4z'],
  more: ['M5 12h.01', 'M12 12h.01', 'M19 12h.01'],
  file: ['M15 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V7z', 'M14 2v5h6'],
  bold: ['M7 5h6a3.5 3.5 0 0 1 0 7H7z', 'M7 12h7a3.5 3.5 0 0 1 0 7H7z'],
  italic: ['M19 5h-8M13 19H5M15 5 9 19'],
  link: ['M10 13a5 5 0 0 0 7.5.5l3-3a5 5 0 0 0-7-7l-1.7 1.7', 'M14 11a5 5 0 0 0-7.5-.5l-3 3a5 5 0 0 0 7 7l1.7-1.7'],
  search: ['M4 11a7 7 0 1 0 14 0 7 7 0 1 0-14 0', 'm20 20-4-4'],
} as const;

export type IconName = keyof typeof PATHS;

/**
 * A picture beside a word, or in a control that has a name. It is drawn in a shadow
 * root, so that the only markup next to a message is that of the text elements.
 */
export function Icon(props: { name: IconName; size?: number; filled?: boolean }) {
  const draw = (el: HTMLElement) => {
    const svg = document.createElementNS(SVG, 'svg');
    const look = { viewBox: '0 0 24 24', width: props.size ?? 16, height: props.size ?? 16, fill: props.filled ? 'currentColor' : 'none', stroke: 'currentColor', 'stroke-width': props.name === 'more' ? 3 : 1.75, 'stroke-linecap': 'round', 'stroke-linejoin': 'round' };
    for (const [name, value] of Object.entries(look)) svg.setAttribute(name, String(value));
    svg.style.display = 'block';
    for (const d of PATHS[props.name]) svg.appendChild(document.createElementNS(SVG, 'path')).setAttribute('d', d);
    el.attachShadow({ mode: 'open' }).append(svg);
  };
  return <span class="up-icon" aria-hidden="true" ref={draw} />;
}
