from types import SimpleNamespace

import pytest
from anthropic.tools.browser import BetaAbstractBrowserToolset20260801

from cdp_browser import CdpBrowser
from explore import build_task, confirm, cost_usd, is_allowed, parse_recipe, parse_verdict


def test_model_is_offered_screenshots():
    # Set up the toolset without launching Chromium: only the definition sent to the API matters here.
    browser = CdpBrowser.__new__(CdpBrowser)
    BetaAbstractBrowserToolset20260801.__init__(browser)
    assert "screenshot" not in browser.to_dict()["configs"]


@pytest.mark.parametrize(
    "url",
    [
        "https://firewalla.com/products/firewalla-switch-se",
        "firewalla.com/products/firewalla-switch-se",
        "https://www.firewalla.com/",
        "http://firewalla.com/",
        "about:blank",
    ],
)
def test_allows_firewalla_pages(url):
    assert is_allowed(url)


@pytest.mark.parametrize(
    "url",
    [
        "https://firewalla.com.evil.com/",
        "https://evilfirewalla.com/",
        "https://evil.com\\@firewalla.com/",
        "http://192.168.1.1/",
        "http://localhost:9222/json",
        "http://169.254.169.254/latest/meta-data/",
        "javascript:alert(1)",
        "file:///etc/passwd",
        "data:text/html,<h1>hi</h1>",
        "view-source:https://firewalla.com/",
    ],
)
def test_refuses_everything_else(url):
    assert not is_allowed(url)


def test_reads_the_verdict_line():
    assert parse_verdict("It says Add to cart.\nVERDICT: IN_STOCK") == "IN_STOCK"


def test_tolerates_markdown_around_the_verdict():
    assert parse_verdict("Sold out.\n**VERDICT: OUT_OF_STOCK**") == "OUT_OF_STOCK"


def test_takes_the_last_verdict_line():
    text = "Format is VERDICT: UNKNOWN until I know.\nVERDICT: BLOCKED"
    assert parse_verdict(text) == "BLOCKED"


def test_no_verdict_line_is_none():
    assert parse_verdict("I think it is in stock.") is None


def test_unrecognised_verdict_is_none():
    assert parse_verdict("VERDICT: MAYBE") is None


def test_model_is_offered_javascript_exec_when_enabled():
    browser = CdpBrowser.__new__(CdpBrowser)
    BetaAbstractBrowserToolset20260801.__init__(
        browser, configs={"javascript_exec": {"enabled": True}}, confirm=confirm
    )
    assert browser.to_dict()["configs"].get("javascript_exec") != {"enabled": False}


def confirm_context(member, tab_url):
    return SimpleNamespace(member=member, tab_url=tab_url)


def test_confirm_allows_javascript_only_on_allowed_hosts():
    assert confirm(confirm_context("javascript_exec", "https://firewalla.com/products/x"))
    assert not confirm(confirm_context("javascript_exec", "https://evil.com/"))
    assert not confirm(confirm_context("javascript_exec", None))


def test_confirm_allows_other_members():
    assert confirm(confirm_context("navigate", None))


def test_reads_the_recipe_block():
    text = (
        "Both options are sold out.\n"
        '```json\n{"url": "https://firewalla.com/p.js", "extract_js": "document.title"}\n```\n'
        "VERDICT: OUT_OF_STOCK"
    )
    assert parse_recipe(text) == {"url": "https://firewalla.com/p.js", "extract_js": "document.title"}


def test_no_recipe_block_is_none():
    assert parse_recipe("VERDICT: IN_STOCK") is None


def test_recipe_without_extract_js_is_none():
    assert parse_recipe('```json\n{"url": "https://firewalla.com/"}\n```') is None


def test_recipe_with_broken_json_is_none():
    assert parse_recipe('```json\n{"url": "https://firewalla.com/",\n```') is None


def test_cost_counts_each_token_kind_at_its_price():
    usage = SimpleNamespace(
        input_tokens=1_000_000,
        cache_creation_input_tokens=None,
        cache_read_input_tokens=2_000_000,
        output_tokens=100_000,
    )
    prices = {
        "input_tokens": 4.00,
        "cache_creation_input_tokens": 5.00,
        "cache_read_input_tokens": 0.20,
        "output_tokens": 20.00,
    }
    assert cost_usd(usage, prices) == pytest.approx(4.00 + 0.40 + 2.00)


def test_cost_refuses_tokens_without_a_price():
    usage = SimpleNamespace(
        input_tokens=10, cache_creation_input_tokens=5, cache_read_input_tokens=0, output_tokens=1
    )
    with pytest.raises(ValueError):
        cost_usd(usage, {"input_tokens": 0.10, "output_tokens": 0.50})


def test_task_is_about_the_question_asked():
    task = build_task("Can the Firewalla Switch X be bought right now?", "https://firewalla.com/products/x")
    assert "Can the Firewalla Switch X be bought right now?" in task
    assert "https://firewalla.com/products/x" in task
    assert "Switch SE" not in task
