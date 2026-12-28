# Visual concept: operations desk

Sentinel should feel like a well-kept instrument on an on-call engineer's second monitor: calm when nothing is wrong, unmistakable when something is. The reference is a printed network operations log and a lab instrument panel, not a sci-fi command centre.

## Principles

1. **State first, decoration never.** The first thing on every screen is what is broken right now. Colour is reserved for state; everything else is neutral.
2. **Dense but legible.** 13–14 px interface text, 32–36 px table rows, tabular numerals everywhere numbers line up. Whitespace separates groups, not every element.
3. **Typed values look typed.** URLs, latencies, status codes, run IDs and timestamps are set in IBM Plex Mono. Prose and labels are IBM Plex Sans.
4. **One accent.** Acid lime marks the single primary action and focus. It is never used for status.
5. **Status is never colour alone.** Each state has a glyph shape and a word: ● Up, ◆ Degraded, ■ Down, ○ Paused, ◌ No data.
6. **Show provenance.** Every chart states its unit, window, bucket size, sample count and timezone, and has a table equivalent.

## Palette (dark application)

| Token | Value | Use |
|---|---|---|
| `--canvas` | `#0e0f10` | page background |
| `--surface-1` | `#151618` | panels, sidebar |
| `--surface-2` | `#1b1c1f` | raised rows, inputs |
| `--surface-3` | `#232529` | hover, selected |
| `--border` | `#2a2c31` | hairlines |
| `--border-strong` | `#3a3d43` | inputs, dividers that matter |
| `--text` | `#ece8df` | warm off-white body text |
| `--text-muted` | `#a39f96` | secondary text (7.4:1 on canvas) |
| `--text-faint` | `#7a766f` | tertiary metadata only (4.6:1) |
| `--accent` | `#c8f031` | primary action, focus ring |
| `--positive` | `#5ccb8a` | up |
| `--warning` | `#f2b443` | degraded, acknowledged |
| `--destructive` | `#f26a5e` | down, destructive actions |
| `--info` | `#86aee0` | informational events |

The public status page uses a light, paper-like variant (`#fbfaf7` canvas, `#1b1c1f` text) so customers do not land inside an operator console.

## Type scale

12 / 13 / 14 / 16 / 20 / 24 px, line heights 16 / 18 / 20 / 22 / 28 / 32. Page titles are 20 px semibold. Work screens have no display headlines.

## Layout

* 224 px persistent sidebar: workspace switcher, primary navigation, user + role.
* Header: view title and context, period selector (1h / 24h / 7d), live connection state and "updated N s ago".
* Overview is one composed sheet: a single summary rule (not a grid of stat tiles), the main latency/availability timeline with incident bands, a service × time health matrix, and a live event log.
* Monitors is a dense table with a right-hand inspector; detail pages use tabs.
* Below 900 px the sidebar collapses into a top bar and drawer; tables become stacked rows; the overview reorders to active incidents first, then service health.

## Motion

120–160 ms ease-out for hover and panel transitions only. Live updates do not animate numbers. `prefers-reduced-motion` disables all transitions.
