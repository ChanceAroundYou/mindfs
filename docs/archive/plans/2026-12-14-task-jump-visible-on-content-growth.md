# Task jump button reacts to content growth

> Scope IDs: G-ZH（claimed 2026-12-14T14:38Z）

## Problem

When the task detail panel is already at the bottom, asynchronous activity growth increases the distance from bottom without changing `scrollTop`. The jump-to-latest button currently only recomputes visibility on scroll, so it stays hidden despite the user no longer seeing the latest content.

## Acceptance

- Reproduce the button remaining hidden after content growth while the scroll position is stationary.
- Recompute visibility when the scroll container's content size changes.
- Preserve scroll-only behavior and correctly clean up observation on unmount/container replacement.
- Verify in the isolated desktop-sized Chromium/WebView-compatible scenario and targeted frontend tests.
