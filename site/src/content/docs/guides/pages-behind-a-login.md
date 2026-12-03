---
title: Pages behind a login
description: Why the app doesn't watch pages that you must sign in to see.
---

The app doesn't monitor pages that you must sign in to see, and that's on purpose. When Claude finds a login page, it
stops and reports that the page needs a login. It never signs in. These are the reasons:

- **Your session would be at risk.** To stay signed in, the app would keep the site's session cookies, which work like
  your password. They would be in the browser while it runs that site's pages, so an exploit in one of those pages
  could steal them.
- **Automatic sign-in rarely works.** Most sites with accounts use two-factor codes, CAPTCHAs or bot checks on their
  login page. To sign in yourself instead, you would need a live view of the locked-down browser. You would also have
  to sign in again each time the session ends.
- **Many logins go through another site,** such as "Sign in with Google". The browser stays on the site that you ask
  about, so it can't follow them.
- **Your personal data would go to Claude.** Pages behind a login often show it, and the app sends page text and
  screenshots to Claude.
