# AI website monitor

A self-hosted web app that watches web pages for you. You ask a plain-language question about a page, such as "Is
this product in stock?". Claude explores the page once in a locked-down Chromium and writes a recipe. Scheduled checks
then run the recipe without a model, and you are notified when the answer changes. It runs with Docker Compose on
`localhost:9999`.

- Design: `docs/superpowers/specs/2026-12-01-ai-website-monitor-design.md`
- Implementation plan: `docs/superpowers/plans/2026-12-01-ai-website-monitor.md`

`spike/` holds the 2026-11-30 Python spike. It is kept for reference only and is not built or shipped.
