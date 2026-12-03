// @ts-check
// The documentation website. GitHub Pages serves it at https://mvilrokx.github.io/changedetection.ai/, so every URL
// starts with the repository's name. Links between pages are relative, since Markdown links don't get that prefix.
import starlight from '@astrojs/starlight';
import { defineConfig } from 'astro/config';

const repo = 'https://github.com/mvilrokx/changedetection.ai';

export default defineConfig({
  site: 'https://mvilrokx.github.io',
  base: '/changedetection.ai',
  integrations: [
    starlight({
      title: 'AI website monitor',
      description:
        'A self-hosted app that watches web pages for you. Ask a question in plain words, and get an alert when the answer changes.',
      favicon: '/favicon.svg',
      social: [{ icon: 'github', label: 'GitHub', href: repo }],
      editLink: { baseUrl: `${repo}/edit/main/site/` },
      customCss: ['./src/styles/custom.css'],
      sidebar: [
        { label: 'Start here', items: ['how-it-works', 'security'] },
        { label: 'Install', items: ['install/proxmox', 'install/docker'] },
        { label: 'Guides', items: ['guides/login', 'guides/pages-behind-a-login', 'guides/troubleshooting'] },
        { label: 'Reference', items: ['reference/settings', 'reference/development'] },
      ],
    }),
  ],
});
