# AI website monitor

A self-hosted web app that uses artificial intelligence (AI) to watch web pages for you. You ask a plain-language
question about a page, such as "Is this product in stock?". Claude explores the page once in a locked-down Chromium
and writes a recipe. Scheduled checks then run the recipe without a model. When the answer changes, the app sends you a
notification.

**Documentation:** <https://mvilrokx.github.io/changedetection.ai/>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="site/src/assets/architecture-dark.svg">
  <img src="site/src/assets/architecture-light.svg" width="1040"
    alt="Diagram of the parts. Your web browser uses the app, which holds the secrets. The app asks the Claude API
    to explore pages and judge changes, sends notifications, and drives Chromium. Chromium sits in a sandbox network
    and reaches websites only through a proxy. The app drops connections from the sandbox, and the proxy refuses
    private addresses. Numbers 1 to 5 mark the steps from a question to an alert.">
</picture>

The numbers follow the steps in [How it works](https://mvilrokx.github.io/changedetection.ai/how-it-works/).

## Install

**On Proxmox,** run this as root in the Proxmox shell. It creates a Linux container (LXC) and installs everything:

```sh
bash -c "$(curl -fsSL https://raw.githubusercontent.com/mvilrokx/changedetection.ai/main/deploy/proxmox/website-monitor.sh)"
```

**With Docker Compose,** you need Docker 28 or newer and a Claude API key:

```sh
cp .env.example .env    # then set ANTHROPIC_API_KEY in .env
make up                 # then open http://localhost:9999
```

## Read more

- [How it works](https://mvilrokx.github.io/changedetection.ai/how-it-works/)
- [Security](https://mvilrokx.github.io/changedetection.ai/security/): the walls around the browser, and what leaves
  your computer
- [Install on Proxmox](https://mvilrokx.github.io/changedetection.ai/install/proxmox/) and
  [with Docker Compose](https://mvilrokx.github.io/changedetection.ai/install/docker/): updates, backups and options
- [Login](https://mvilrokx.github.io/changedetection.ai/guides/login/): give each person their own monitors
- [Settings](https://mvilrokx.github.io/changedetection.ai/reference/settings/)
- [When something goes wrong](https://mvilrokx.github.io/changedetection.ai/guides/troubleshooting/)

The pages are in [`site/src/content/docs/`](site/src/content/docs/). To change one, see
[Development](https://mvilrokx.github.io/changedetection.ai/reference/development/).
