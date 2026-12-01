"""Spike, exploration run: Claude drives a real Chromium in the container to answer a question about a firewalla.com
page, then writes a recipe that later checks run without it (see routine_check.py). Throwaway code.

Usage: explore.py <monitor-name> <start-url> <question...>

Run inside the container (see README.md). HEADLESS=1 runs Chromium headless; the default is a visible Chromium on the
container's virtual display, which looks more like a person's browser to the site.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
from pathlib import Path
from urllib.parse import urlsplit

from anthropic import Anthropic
from anthropic.tools import ToolError
from anthropic.tools.browser import BetaConfirmContext, BetaURLContext

from cdp_browser import CdpBrowser

MODEL = "claude-opus-5-5"
# Dollars per million tokens. A cache write (5-minute cache) costs 1.25x input.
PRICES = {
    "input_tokens": 4.00,
    "cache_creation_input_tokens": 5.00,
    "cache_read_input_tokens": 0.20,
    "output_tokens": 20.00,
}
TOKEN_KINDS = ("input_tokens", "cache_creation_input_tokens", "cache_read_input_tokens", "output_tokens")
ALLOWED_HOSTS = ("firewalla.com",)
OUT_DIR = Path("/out")
VERDICTS = ("IN_STOCK", "OUT_OF_STOCK", "BLOCKED", "UNKNOWN")
SCHEME_PREFIX = re.compile(r"[a-z][a-z0-9+.-]*:", re.IGNORECASE)
VERDICT_LINE = re.compile(r"VERDICT:\s*([A-Z_]+)")
RECIPE_BLOCK = re.compile(r"```json\s*(.*?)```", re.DOTALL)


def build_task(question: str, start_url: str) -> str:
    return f"""{question} Start at {start_url}.
If that page doesn't answer the question, look elsewhere on firewalla.com.

A button's text doesn't show whether it is disabled, so take a screenshot when you need to see the page.
If the page shows something in between, such as a pre-order or a bundle-only offer, say what it shows.

If a bot check or "verifying your connection" page appears, wait for it to clear, re-reading the page between waits,
for up to about 30 seconds. If it doesn't clear, stop there and answer BLOCKED. Don't try to solve a CAPTCHA.

Then make this question cheap to answer again later without you. Find one URL on firewalla.com and a JavaScript
expression that, run on that page once it has loaded, returns a short string (at most about 2,000 characters) holding
exactly what the question needs. A later check runs it in a fresh browser and compares the string with the one from
the check before, so it must not include anything that changes for other reasons, such as timestamps, recommendations
or other products. Test the expression with javascript_exec on that URL before you give it.

End your answer with the recipe as a json code block with the keys "url" and "extract_js", followed by exactly one
line of this form:
VERDICT: <{"|".join(VERDICTS)}>
"""


def is_allowed(url: str) -> bool:
    if url.lower() == "about:blank":
        return True
    with_scheme = url if SCHEME_PREFIX.match(url) else f"https://{url}"
    # A browser reads "\" as "/" in a web URL, so judge the URL the way the browser will.
    try:
        parts = urlsplit(with_scheme.replace("\\", "/"))
    except ValueError:
        return False
    host = (parts.hostname or "").lower()
    listed = any(host == name or host.endswith(f".{name}") for name in ALLOWED_HOSTS)
    return parts.scheme in ("http", "https") and listed


def url_policy(_context: BetaURLContext, url: str) -> None:
    if not is_allowed(url):
        raise ToolError(f"blocked: {url} is not on an allowed host")


def confirm(context: BetaConfirmContext) -> bool:
    # javascript_exec runs with the page's authority, so allow it only on pages the URL policy would allow.
    if context.member != "javascript_exec":
        return True
    return context.tab_url is not None and is_allowed(context.tab_url)


def parse_verdict(text: str) -> str | None:
    matches = VERDICT_LINE.findall(text)
    if not matches or matches[-1] not in VERDICTS:
        return None
    return matches[-1]


def parse_recipe(text: str) -> dict | None:
    blocks = RECIPE_BLOCK.findall(text)
    if not blocks:
        return None
    try:
        recipe = json.loads(blocks[-1])
    except json.JSONDecodeError:
        return None
    if not isinstance(recipe.get("url"), str) or not isinstance(recipe.get("extract_js"), str):
        return None
    return {"url": recipe["url"], "extract_js": recipe["extract_js"]}


def cost_usd(usage, prices: dict) -> float:
    total = 0.0
    for kind in TOKEN_KINDS:
        tokens = getattr(usage, kind) or 0
        if tokens and kind not in prices:
            raise ValueError(f"no price for {kind}")
        total += tokens * prices.get(kind, 0) / 1_000_000
    return total


def print_message(message) -> None:
    for block in message.content:
        if block.type == "text":
            print(block.text)
        elif block.type == "tool_use":
            print(f"-> {block.name} {json.dumps(block.input)}")


def main() -> None:
    parser = argparse.ArgumentParser(description="Explore a page and write a recipe for routine checks.")
    parser.add_argument("monitor", help="a name for this monitor; its files go in out/<monitor>/")
    parser.add_argument("start_url")
    parser.add_argument("question", nargs="+")
    args = parser.parse_args()
    question = " ".join(args.question)
    if not is_allowed(args.start_url):
        sys.exit(f"the start URL is not on an allowed host: {args.start_url}")
    monitor_dir = OUT_DIR / args.monitor
    monitor_dir.mkdir(exist_ok=True)

    headless = os.environ.get("HEADLESS", "0") != "0"
    mode = "headless" if headless else "headed"
    client = Anthropic()

    final = None
    steps = 0
    cost = 0.0
    tokens = dict.fromkeys(TOKEN_KINDS, 0)
    with CdpBrowser(
        headless=headless,
        url_policy=url_policy,
        configs={"javascript_exec": {"enabled": True}},
        confirm=confirm,
    ) as browser:
        runner = client.beta.messages.tool_runner(
            model=MODEL,
            max_tokens=16000,
            max_iterations=25,
            tools=[browser],
            # Each step re-sends the whole conversation; caching bills the repeated part at 5% of the input price.
            cache_control={"type": "ephemeral"},
            # If the model declines on safety grounds, the server retries on its default fallback model.
            betas=["server-side-fallback-2026-07-01"],
            fallbacks="default",
            messages=[{"role": "user", "content": build_task(question, args.start_url)}],
        )
        for message in runner:
            print_message(message)
            steps += 1
            cost += cost_usd(message.usage, PRICES)
            for kind in TOKEN_KINDS:
                tokens[kind] += getattr(message.usage, kind) or 0
            final = message
        browser.save_screenshot(monitor_dir / f"{mode}.png")

    text = "".join(block.text for block in final.content if block.type == "text")
    print(f"\n[{mode}] verdict={parse_verdict(text)} stop_reason={final.stop_reason} steps={steps}")
    print(f"[{mode}] tokens: {json.dumps(tokens)}")
    print(f"[{mode}] cost: ${cost:.3f}")
    recipe = parse_recipe(text)
    if recipe is None:
        sys.exit("no usable recipe in the final answer")
    (monitor_dir / "recipe.json").write_text(json.dumps({"question": question, **recipe}, indent=2))
    print(f"[{mode}] recipe saved to out/{args.monitor}/recipe.json")


if __name__ == "__main__":
    main()
