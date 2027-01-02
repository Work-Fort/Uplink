// SPDX-License-Identifier: Apache-2.0
// The layout. Every color, radius and shadow is a token of the theme, which Scope
// brings. A build has no stylesheet of its own, so the page adopts this one while the
// UI is shown.
const CSS = `
/* Clipped, since something hidden can still be scrolled by a focus inside it. */
.uplink { position: relative; display: flex; overflow: clip; height: 100dvh; --up-sheet: 640px; background: var(--void-color-bg); color: var(--void-color-text); font: var(--void-text-base) / var(--void-leading-normal) var(--void-font-sans); }
.uplink *, .uplink *::before, .uplink *::after { box-sizing: border-box; }
.uplink h1, .uplink h2 { margin: 0; font-size: var(--void-text-xl); font-weight: var(--void-weight-semibold); line-height: 1.3; letter-spacing: -0.012em; }
.up-icon { display: inline-flex; flex: none; }
.up-grow { flex: 1; }
.up-note { display: flex; flex-direction: column; gap: var(--void-space-3); padding: var(--void-space-4) var(--void-space-5); }
.up-address, .uplink time { color: var(--void-color-text-muted); font-weight: var(--void-weight-normal); }
.uplink time { flex: none; font-size: var(--void-text-xs); white-space: nowrap; font-variant-numeric: tabular-nums; }

/* Navigation */
.uplink > void-sidebar { width: 220px; gap: var(--void-space-4); padding: var(--void-space-4) var(--void-space-3); }
.up-brand { flex: none; padding: 0 var(--void-space-2); font-size: var(--void-text-lg); font-weight: var(--void-weight-semibold); letter-spacing: -0.015em; }
.up-nav { flex: 1; min-height: 0; display: flex; flex-direction: column; gap: var(--void-space-3); overflow-y: auto; }
.up-nav > * { flex: none; }
.up-nav > .up-grow { flex: 1; }
.up-nav > void-button { width: 100%; }
.up-boxes { display: flex; flex-direction: column; gap: 2px; }
.uplink :is(.up-nav, .up-panel) void-nav-links { display: flex; flex-direction: column; flex-wrap: nowrap; align-items: stretch; gap: 2px; }
.uplink :is(.up-nav, .up-panel) void-nav-links > a { display: flex; flex: none; align-items: center; gap: var(--void-space-3); height: 2.125rem; padding: 0 var(--void-space-2); color: var(--void-color-text-secondary); text-decoration: none; }
.uplink :is(.up-nav, .up-panel) void-nav-links > a:hover { background: var(--void-color-bg-hover); color: var(--void-color-text); }
.uplink :is(.up-nav, .up-panel) void-nav-links > a[aria-current] { color: var(--void-color-text); font-weight: var(--void-weight-medium); }
.uplink .up-nav .up-folders > a[aria-current], .uplink .up-nav .up-utilities > a[aria-current] { background: var(--void-color-bg-active); }
/* A row like those above it, which opens the others. Its name is under theirs, where they have an avatar. */
.uplink .up-others, .uplink .up-others > void-popover-trigger { display: block; width: 100%; }
.uplink .up-others-row { display: flex; justify-content: flex-start; gap: var(--void-space-3); width: 100%; height: 2.125rem; margin: 0; padding: 0 var(--void-space-2) 0 calc(var(--void-space-2) + 1.75rem + var(--void-space-3)); border: 0; border-radius: var(--void-radius-md); color: var(--void-color-text-secondary); font-size: max(var(--void-type-body-size), var(--void-touch-row-text)); font-weight: var(--void-weight-normal); text-align: start; }
.uplink .up-others-row:hover { background: var(--void-color-bg-hover); color: var(--void-color-text); }
.uplink .up-others[open] .up-others-row { background: var(--void-color-bg-active); color: var(--void-color-text); }
.uplink .up-others > void-popover-content { width: 18.75rem; padding: var(--void-space-2); }
.uplink .up-others > void-popover-content:popover-open { display: flex; flex-direction: column; gap: var(--void-space-2); max-height: min(26rem, 100dvh - var(--void-space-8)); overflow: hidden; }
:is(.up-others, .up-panel) .up-search { flex: none; }
.up-found { flex: 1; min-height: 0; overflow-y: auto; overscroll-behavior: contain; display: flex; flex-direction: column; gap: var(--void-space-2); }
.up-found > * { flex: none; }
.up-found > void-button { align-self: flex-start; margin: 0 0 var(--void-space-1) var(--void-space-2); }
.up-label { flex: 1; min-width: 0; line-height: 1.5; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.up-count { flex: none; font-variant-numeric: tabular-nums; }
.up-sensitive { display: inline-flex; color: var(--void-color-warning); }

.uplink void-avatar { flex: none; --tone: var(--void-color-text-secondary); background: color-mix(in srgb, var(--tone) 18%, var(--void-color-bg)); color: color-mix(in srgb, var(--tone) 80%, var(--void-color-text)); }
.uplink void-avatar[data-tone="info"] { --tone: var(--void-color-info); }
.uplink void-avatar[data-tone="success"] { --tone: var(--void-color-success); }
.uplink void-avatar[data-tone="highlight"] { --tone: var(--void-color-highlight); }
.uplink void-avatar[data-tone="warning"] { --tone: var(--void-color-warning); }
.uplink void-avatar[data-tone="notice"] { --tone: var(--void-color-notice); }

/* The middle */
.up-pane { position: relative; flex: 1; min-width: 0; display: flex; flex-direction: column; overflow: clip; container-type: inline-size; }
.uplink[data-size="wide"]:has(> .up-sheet) > .up-pane { margin-inline-end: calc(min(var(--up-sheet), 50%) + var(--void-space-3)); }
.uplink:has(> .up-composer) { --up-sheet: 560px; }
.up-head { flex: none; display: flex; align-items: center; gap: var(--void-space-3) var(--void-space-4); min-height: 4rem; padding: var(--void-space-3) var(--void-space-5); border-bottom: 1px solid var(--void-color-border); }
.up-head h1 { white-space: nowrap; }
.up-filters { flex: none; }
.uplink .up-filters void-segmented-control-item { white-space: nowrap; }
.uplink .up-filter { flex: none; width: auto; }
.up-search { position: relative; display: block; flex: 1; min-width: 0; }
.up-search > .up-icon { position: absolute; z-index: 1; inset-inline-start: var(--void-space-3); top: 50%; translate: 0 -50%; color: var(--void-color-text-muted); pointer-events: none; }
.uplink .up-search input { padding-inline-start: var(--void-space-9); }
@container (max-width: 27rem) {
  .up-head:not(.up-top, .up-sub) { flex-wrap: wrap; justify-content: space-between; }
  .up-head:not(.up-top, .up-sub) .up-search { flex: 1 0 100%; }
}
/* With one more filter there is less room for the search. */
@container (max-width: 34rem) {
  .up-head:not(.up-top, .up-sub):has(.up-filter) { flex-wrap: wrap; }
  .up-head:not(.up-top, .up-sub):has(.up-filter) .up-search { flex: 1 0 100%; }
}
.up-scroll { flex: 1; min-height: 0; overflow-y: auto; overscroll-behavior: contain; }
.up-padded { padding: var(--void-space-5); }
.up-pages:not(:empty) { padding: var(--void-space-4) var(--void-space-5); }

/* How much of a limit is used */
.up-usage { display: flex; flex-wrap: wrap; align-items: baseline; gap: var(--void-space-1h) 0; max-width: 20rem; white-space: pre; font-variant-numeric: tabular-nums; }
.up-used { color: var(--void-color-text); font-size: var(--void-text-lg); font-weight: var(--void-weight-semibold); line-height: 1.2; }
.up-limit { color: var(--void-color-text-muted); font-size: var(--void-text-sm); }
.up-usage > void-progress { flex: 0 0 100%; }
/* On a dialog the track is else too faint to show what is left. */
.uplink .up-usage .void-progress-track { background: var(--void-color-border-strong); }

/* Rows of mail */
.uplink void-list { display: block; }
.uplink .up-mail { position: relative; display: flex; align-items: center; gap: var(--void-space-3); height: 4.375rem; padding: var(--void-space-3) var(--void-space-5) var(--void-space-3) var(--void-space-3); border: 0; border-bottom: 1px solid var(--void-color-border); border-radius: 0; color: var(--void-color-text-secondary); font-size: var(--void-text-base); }
.uplink .up-mail:not([selected]):hover { background: var(--void-color-bg-hover); }
.uplink .up-mail[selected] { background: var(--void-color-bg-active); }
.up-dot { flex: none; width: 8px; height: 8px; border-radius: var(--void-radius-full); }
.up-unread .up-dot { background: var(--void-color-info); }
.up-lines { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 3px; }
.up-line { display: flex; align-items: center; gap: var(--void-space-2); min-width: 0; }
.up-line > void-badge { flex: none; }
.up-who { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.up-mail .up-who, .uplink .up-mail .up-what { color: var(--void-color-text-secondary); font-weight: var(--void-weight-normal); }
.up-mail[selected] .up-who, .uplink .up-mail[selected] .up-what { color: var(--void-color-text); }
.up-unread .up-who, .uplink .up-unread .up-what { color: var(--void-color-text); font-weight: var(--void-weight-semibold); }
.uplink .up-unread time { color: var(--void-color-info); }
.up-what, .up-preview { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.uplink .up-what { flex: 0 1 auto; text-decoration: none; }
.up-what:has(+ .up-preview) { flex: none; max-width: 62%; }
/* The whole row opens the message. */
.up-what::after { content: ""; position: absolute; inset: 0; }
.uplink .up-what:focus-visible { outline: none; }
.up-what:focus-visible::after { outline: var(--void-focus-ring-width) solid var(--void-focus-ring-color); outline-offset: calc(-1 * var(--void-focus-ring-width)); }
.up-preview { flex: 1; min-width: 0; color: var(--void-color-text-muted); font-size: var(--void-text-sm); }
.up-status { flex: none; display: inline-flex; align-items: center; gap: var(--void-space-2); margin-inline-start: auto; font-size: var(--void-text-sm); }
.up-marks { flex: none; display: inline-flex; align-items: center; gap: var(--void-space-2); margin-inline-start: auto; color: var(--void-color-text-muted); }
.up-marks span { display: inline-flex; }
.up-star { opacity: .45; }
.up-star.up-on { color: var(--void-color-caution); opacity: 1; }

/* The parts of the inbox. Each header lines up with the rows below it. */
.uplink .up-section { border: 0; border-radius: 0; background: none; }
.uplink .up-section > void-collapsible-trigger { justify-content: flex-start; min-height: 2.5rem; padding: var(--void-space-2) var(--void-space-5) var(--void-space-2) var(--void-space-3); border-bottom: 1px solid var(--void-color-border); border-radius: 0; background: var(--void-color-surface); font-weight: var(--void-weight-semibold); }
.uplink .up-section > void-collapsible-trigger:hover { background: var(--void-color-bg-hover); }
.uplink .up-section > void-collapsible-trigger::after { order: -1; transform: rotate(-90deg); }
.uplink .up-section[open] > void-collapsible-trigger::after { transform: none; }
.uplink .up-section > void-collapsible-content, .uplink .up-section[open] > void-collapsible-content { padding: 0; }
.up-section .up-count { color: var(--void-color-text-muted); font-weight: var(--void-weight-normal); }

/* Sheets */
.up-sheet { position: absolute; z-index: 2; inset-block: var(--void-space-3); inset-inline-end: var(--void-space-3); width: min(var(--up-sheet), 50%); display: flex; flex-direction: column; overflow: clip; outline: none; border: 1px solid var(--void-color-border-strong); border-radius: var(--void-radius-xl); background: var(--void-color-bg-elevated); box-shadow: var(--void-shadow-xl), var(--void-shadow-lg); }
.uplink[data-size="medium"] > .up-sheet { width: min(var(--up-sheet), 100% - 220px - var(--void-space-6)); }
.up-bar { flex: none; display: flex; align-items: center; gap: var(--void-space-2); min-height: 4rem; padding: var(--void-space-2) var(--void-space-4) var(--void-space-2) var(--void-space-6); border-bottom: 1px solid var(--void-color-border); }
.up-bar void-actions { flex-wrap: nowrap; }
.up-close { margin-inline-start: auto; }
.up-message { flex: 1; min-height: 0; overflow-y: auto; overscroll-behavior: contain; display: flex; flex-direction: column; gap: var(--void-space-6); padding: var(--void-space-6); }
.up-message > * { flex: none; }
.up-message h2 { overflow-wrap: anywhere; }
.uplink .up-message void-prose { max-width: 40rem; font-size: 0.9375rem; line-height: 1.65; overflow-wrap: anywhere; }
.up-people { display: grid; grid-template-columns: auto minmax(0, 1fr) auto; align-items: center; gap: var(--void-space-1) var(--void-space-3); }
.up-people > void-avatar { grid-row: 1 / 3; }
.up-people .up-who { flex: none; max-width: 70%; font-weight: var(--void-weight-medium); }
/* Never cut off: the address says who it is from, and the name doesn't. */
.up-people .up-line { flex-wrap: wrap; row-gap: 0; }
.up-people .up-address { min-width: 0; overflow-wrap: anywhere; font-size: var(--void-text-sm); }
.up-people .up-to { grid-area: 2 / 2; }
.uplink .up-checks { display: contents; }
.uplink .up-checks > void-collapsible-trigger { grid-area: 2 / 3; width: auto; gap: var(--void-space-1h); margin-inline-end: calc(-1 * var(--void-space-2)); padding: var(--void-space-1) var(--void-space-2); border-radius: var(--void-radius-md); font-size: var(--void-text-xs); color: var(--void-color-text-secondary); }
.uplink .up-checks > void-collapsible-trigger::after { width: 12px; height: 12px; }
.uplink .up-checks > void-collapsible-content { grid-area: 3 / 2 / 4 / 4; }
.uplink .up-checks:not([open]) > void-collapsible-content { display: none; }

.up-files { display: flex; flex-direction: column; gap: var(--void-space-3); }
.up-file { display: flex; align-items: center; gap: var(--void-space-3); max-width: 26rem; padding: var(--void-space-3); border: 1px solid var(--void-color-border-strong); border-radius: var(--void-radius-lg); background: var(--void-color-surface); }
.up-filename { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.up-tile { flex: none; display: grid; place-items: center; width: 2.5rem; height: 2.5rem; border-radius: var(--void-radius-md); background: var(--void-color-error-subtle); color: var(--void-color-error); }
.up-gone { border-style: dashed; color: var(--void-color-text-muted); }
.up-gone .up-tile { background: var(--void-color-bg-hover); color: inherit; }
.up-file void-actions { flex: none; flex-wrap: nowrap; }

/* Writing */
.up-writing { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.up-fields { flex: 1; min-height: 0; overflow-y: auto; display: flex; flex-direction: column; padding: 0 var(--void-space-6) var(--void-space-4); }
.up-fields > * { flex: none; }
.up-fields > :is(void-alert, void-skeleton, void-actions) { margin-top: var(--void-space-4); }
.up-by { padding-top: var(--void-space-4); }
.uplink .up-fields void-field:not(void-dialog *) { flex-direction: row; align-items: center; gap: var(--void-space-2); min-height: 3rem; border-bottom: 1px solid var(--void-color-border); }
.uplink .up-fields void-field:not(void-dialog *):focus-within { border-color: var(--void-color-border-focus); box-shadow: 0 1px 0 var(--void-color-border-focus); }
.uplink .up-fields .void-field-label:not(void-dialog *) { flex: none; width: 4.5rem; color: var(--void-color-text-muted); font-size: var(--void-text-base); font-weight: var(--void-weight-normal); }
.uplink .up-fields .void-field-control:not(void-dialog *) { flex: 1; min-width: 0; }
.uplink .up-fields :is(input, select, textarea):not(void-dialog *), .uplink .up-fields :is(input, select, textarea):not(void-dialog *):is(:hover, :focus) { border-color: transparent; background: transparent; box-shadow: none; padding-inline-start: 0; }
.uplink .up-fields void-select::after { inset-inline-end: 2px; }
.uplink .up-fields select option { background: var(--void-color-bg-elevated); color: var(--void-color-text); }
.uplink .up-rare { border: 0; border-radius: 0; background: none; }
.uplink .up-rare > void-collapsible-trigger { min-height: 2.5rem; padding: 0; border-bottom: 1px solid var(--void-color-border); border-radius: 0; color: var(--void-color-text-muted); font-weight: var(--void-weight-normal); }
.uplink .up-rare > void-collapsible-content, .uplink .up-rare > void-collapsible-content > * { padding: 0; }
.up-text { flex: 1 0 auto; display: flex; flex-direction: column; }
/* It stays in sight above a long text. */
.up-format { position: sticky; z-index: 1; top: 0; padding: var(--void-space-2) 0; border-bottom: 1px solid var(--void-color-border); background: var(--void-color-bg-elevated); }
.uplink .up-format { flex-wrap: nowrap; }
.uplink .up-format void-toggle:not([pressed]) { border-color: transparent; background: transparent; }
.up-editor { flex: 1; min-height: 12rem; padding: var(--void-space-3) 0; outline: none; font-size: 0.9375rem; line-height: 1.65; white-space: pre-wrap; overflow-wrap: anywhere; }
.up-text:focus-within > .up-format { border-color: var(--void-color-border-focus); }
.up-editor > :first-child { margin-top: 0; }
.uplink .up-editor :is(p, pre, blockquote, ul, ol) { margin: 0 0 var(--void-space-2); }
.uplink .up-editor :is(ul, ol) { padding-inline-start: 1.5rem; }
.uplink .up-editor ul { list-style: disc; }
.uplink .up-editor ol { list-style: decimal; }
.uplink .up-editor blockquote { padding-inline-start: var(--void-space-3); border-inline-start: 2px solid var(--void-color-border-strong); color: var(--void-color-text-secondary); }
.uplink .up-editor :is(code, pre) { font-family: var(--void-font-mono); font-size: 0.875em; }
.uplink .up-editor a { color: var(--void-color-info); text-decoration: underline; }
.uplink .up-editor :is(h1, h2, h3) { margin: 0 0 var(--void-space-2); }
.up-fields > .up-files { padding-top: var(--void-space-3); }
.up-attach { padding-top: var(--void-space-3); }
.up-foot { flex: none; display: flex; flex-direction: column; gap: var(--void-space-3); padding: var(--void-space-4) var(--void-space-6); border-top: 1px solid var(--void-color-border); }
.uplink .up-foot void-actions { display: flex; flex-wrap: nowrap; }
.up-foot void-dropdown-menu { margin-inline-start: auto; }
.up-reply .up-writing { scroll-margin: var(--void-space-6); }
.up-reply { border: 1px solid var(--void-color-border-strong); border-radius: var(--void-radius-xl); background: var(--void-color-bg-elevated); box-shadow: var(--void-shadow-md); scroll-margin: var(--void-space-6); }
.up-reply .up-fields { overflow: visible; padding-inline: var(--void-space-4); }
.up-reply .up-foot { padding: var(--void-space-3) var(--void-space-4); }

/* A phone */
.uplink[data-size="phone"] .up-pane { container-type: normal; }
.uplink[data-size="phone"] .up-top { gap: var(--void-space-2); min-height: 3.75rem; padding: 0 var(--void-space-4) 0 var(--void-space-2); border: 0; }
.uplink[data-size="phone"] .up-last { border-bottom: 1px solid var(--void-color-border); }
.uplink[data-size="phone"] .up-sub { justify-content: space-between; min-height: 3rem; padding: 0 var(--void-space-4) var(--void-space-2); }
.uplink[data-size="phone"] .up-mail { gap: var(--void-space-2); padding: var(--void-space-3) var(--void-space-4) var(--void-space-3) var(--void-space-2); }
.uplink[data-size="phone"] .up-mail .up-lines { margin-inline-start: var(--void-space-1); }
.uplink[data-size="phone"] .up-padded { padding: var(--void-space-4); }
.uplink[data-size="phone"] .up-scroll:has(+ .up-float)::after { content: ""; display: block; height: 5.5rem; }
.up-float { position: absolute; z-index: 1; inset-block-end: var(--void-space-5); inset-inline-end: var(--void-space-4); border-radius: var(--void-control-radius); box-shadow: var(--void-shadow-lg); }
.uplink[data-size="phone"] > .up-sheet { inset: 0; width: 100%; border: 0; border-radius: 0; background: var(--void-color-bg); box-shadow: none; }
.uplink[data-size="phone"] .up-bar { min-height: 3.75rem; padding: 0 var(--void-space-4); }
.uplink[data-size="phone"] .up-message { padding: var(--void-space-5) var(--void-space-4); }
.uplink[data-size="phone"] .up-composer .up-fields { padding-inline: var(--void-space-4); }
.uplink[data-size="phone"] .up-composer .up-format { background: var(--void-color-bg); }
.uplink[data-size="phone"] .up-composer .up-foot { padding: var(--void-space-3) var(--void-space-4); }
/* Smaller text makes a phone zoom in on the field. */
.uplink[data-size="phone"] :is(input, select, textarea, .up-editor) { font-size: 1rem; }
.up-drawer .up-nav { min-height: 100%; }
/* Why a message failed needs a line of its own here, or it leaves no room for the subject. */
.uplink[data-size="phone"] .up-mail:has(.up-status > void-badge) { height: auto; min-height: 4.375rem; }
.uplink[data-size="phone"] .up-line:has(> .up-status > void-badge) { flex-wrap: wrap; }
.uplink[data-size="phone"] .up-status:has(> void-badge) { flex: 0 0 100%; justify-content: space-between; }
/* Rows that a thumb can hit. */
.uplink[data-size="phone"] :is(.up-nav, .up-panel) void-nav-links > a, .uplink[data-size="phone"] .up-others-row { height: auto; min-height: 2.75rem; }
/* The other mailboxes, in a sheet that floats over the bottom of the page. */
.uplink .up-panel::part(surface) { inset: auto var(--void-space-2) var(--void-space-2); width: auto; height: auto; max-height: min(34rem, 80dvh); overflow: hidden; border: 1px solid var(--void-color-border-strong); border-radius: var(--void-radius-xl); }
.uplink .up-panel > void-drawer-body { display: flex; flex-direction: column; gap: var(--void-space-2); min-height: 0; padding: var(--void-space-3); overflow: hidden; }
`;

let users = 0;
let sheet: CSSStyleSheet | undefined;

/** Styles the page until the last one who asked for it is gone. */
export function adoptStyle(): () => void {
  if (!('adoptedStyleSheets' in document) || typeof CSSStyleSheet.prototype.replaceSync !== 'function') return () => {};
  if (users++ === 0) {
    sheet = new CSSStyleSheet();
    sheet.replaceSync(CSS);
    document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
  }
  return () => {
    if (--users > 0) return;
    document.adoptedStyleSheets = document.adoptedStyleSheets.filter((s) => s !== sheet);
  };
}
