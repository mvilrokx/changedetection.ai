---
title: Development
description: The design documents, the checks, this website and how to publish a release.
---

## Design

- [Design](https://github.com/mvilrokx/changedetection.ai/blob/main/docs/superpowers/specs/2026-12-01-ai-website-monitor-design.md)
- [Implementation plan](https://github.com/mvilrokx/changedetection.ai/blob/main/docs/superpowers/plans/2026-12-01-ai-website-monitor.md)

`spike/` holds the 2026-11-30 Python spike. The project keeps it for reference only, and doesn't build or ship it.

## Checks

`make tools` installs the pinned linters and scanners into `bin/`. `make check` then runs every check that needs no
network: the linters, the prose and Markdown checks, the generated code and the tests with the race detector.

## This website

The pages are Markdown files in `site/src/content/docs/`, and [Starlight](https://starlight.astro.build/) builds them
into this website. To see a change as you make it, run `make site-dev` and open <http://localhost:4321/changedetection.ai/>.
A push to `main` publishes the website on GitHub Pages.

Each diagram is a pair of files in `site/src/assets/`: `name-light.svg` and `name-dark.svg`. A page shows the one that
matches its theme. The two files differ only in their `<style>` block, and `make lint-docs` checks that.

## Releases

To publish a release, push a tag such as `v0.1.0`. The release workflow then builds the archives that the installer
and `update` download.
