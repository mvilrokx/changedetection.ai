---
title: Overview
description: A self-hosted app that watches web pages for you. Ask a question in plain words, and get an alert when the answer changes.
template: splash
hero:
  title: AI website monitor
  tagline: Ask a question about a web page in plain words. Claude finds the answer once, and then the app checks it on a schedule, without AI.
  actions:
    - text: Install on Proxmox
      link: install/proxmox/
      icon: right-arrow
    - text: How it works
      link: how-it-works/
      variant: minimal
---

A self-hosted web app that uses artificial intelligence (AI) to watch web pages for you. You ask a plain-language
question about a page, such as "Is this product in stock?". Claude explores the page once in a locked-down Chromium
and writes a recipe. Scheduled checks then run the recipe without a model. When the answer changes, the app sends you a
notification.

## Where to start

- **On Proxmox,** one command makes a Linux container (LXC) and installs everything: see [Install on Proxmox](install/proxmox/).
- **With Docker Compose,** the app runs on your own computer, at `localhost:9999`: see
  [Install with Docker Compose](install/docker/).
- **To learn what the app does with a page,** see [How it works](how-it-works/), and [Security](security/) for the
  walls around the browser.
