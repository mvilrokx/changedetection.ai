---
title: How it works
description: How the app, Claude and the locked-down browser work together to answer your question.
---

You ask a plain-language question about a page, such as "Is this product in stock?". Claude explores the page once in
a locked-down Chromium and writes a recipe. Scheduled checks then run the recipe without a model. When the answer
changes, the app sends you a notification.

![Diagram of the parts. Your web browser uses the app, which holds the secrets. The app asks the Claude API to explore pages and judge changes, sends notifications, and drives Chromium. Chromium sits in a sandbox network and reaches websites only through a proxy. The app drops connections from the sandbox, and the proxy refuses private addresses. Numbers 1 to 5 mark the steps below.](../../assets/architecture-light.svg)
![Diagram of the parts. Your web browser uses the app, which holds the secrets. The app asks the Claude API to explore pages and judge changes, sends notifications, and drives Chromium. Chromium sits in a sandbox network and reaches websites only through a proxy. The app drops connections from the sandbox, and the proxy refuses private addresses. Numbers 1 to 5 mark the steps below.](../../assets/architecture-dark.svg)

The numbers in the diagram match these steps:

1. You ask a question in the UI. The explorer sends it to Claude Opus 5.5.
2. Claude picks browser actions, such as a click. The app carries out each action in Chromium and sends back the page
   text and a screenshot. At the end, Claude reports a recipe: the page to load and a short script that reads the
   answer.
3. The scheduler runs the recipe in Chromium, without AI. After two failed runs, Claude explores the page again and
   repairs the recipe.
4. When the text that the recipe reads changes, a second run confirms it. Then the judge asks Claude Haiku 5.5 what
   the change means.
5. When the answer changes in the way you asked about, the notifier sends you an alert.

Every call to Claude passes the budget gate first. With Docker Compose, the app, Chromium and the proxy run in three
separate containers. On Proxmox, they run as three services in one Linux container (LXC), without Docker. Each service
runs as its own Linux user instead, and the firewall lets the browser connect only to the proxy.
