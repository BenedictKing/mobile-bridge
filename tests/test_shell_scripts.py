import unittest
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import urljoin, urlsplit


class ScriptTags(HTMLParser):
    # With scripting enabled, browsers treat noscript contents as raw text.
    CDATA_CONTENT_ELEMENTS = (*HTMLParser.CDATA_CONTENT_ELEMENTS, "noscript")

    def __init__(self):
        super().__init__()
        self.scripts = []
        self.template_depth = 0

    def handle_starttag(self, tag, attrs):
        if tag == "template":
            self.template_depth += 1
        elif tag == "script" and self.template_depth == 0:
            self.scripts.append(dict(attrs))

    def handle_endtag(self, tag):
        if tag == "template" and self.template_depth:
            self.template_depth -= 1


def parse_scripts(html):
    document = ScriptTags()
    document.feed(html)
    document.close()
    return document.scripts


class TeamShellTests(unittest.TestCase):
    def test_only_active_scripts_are_collected(self):
        team = '<script src="team.js" defer></script>'
        app = '<script src="app.js" defer></script>'
        for fragment, expected in (
            (team, ["team.js", "app.js"]),
            (f"<template>{team}</template>", ["app.js"]),
            (f"<template><template></template>{team}</template>", ["app.js"]),
            (f"<noscript>{team}</noscript>", ["app.js"]),
        ):
            with self.subTest(fragment=fragment):
                scripts = parse_scripts(fragment + app)
                self.assertEqual([script["src"] for script in scripts], expected)

    def test_ordered_team_entrypoints(self):
        root = Path(__file__).resolve().parents[1]
        for index, page in (
            ("web/index.html", "https://demo.invalid/"),
            ("site/demo-product/web/index.html", "https://demo.invalid/project/demo-product/web/index.html"),
        ):
            with self.subTest(index=index):
                entries = []
                for script in parse_scripts((root / index).read_text(encoding="utf-8")):
                    src = urlsplit(urljoin(page, script.get("src") or ""))
                    name = src.path.rsplit("/", 1)[-1]
                    if name not in ("team.js", "app.js", "team-canvas.js"):
                        continue
                    self.assertEqual(src._replace(query="", fragment="").geturl(), urljoin(page, name))
                    self.assertIn("defer", script, name)
                    self.assertNotIn("async", script, name)
                    self.assertNotIn("nomodule", script, name)
                    self.assertIn((script.get("type") or "").strip().lower(),
                                  ("", "text/javascript", "application/javascript"), name)
                    entries.append(name)
                self.assertEqual(entries, ["team.js", "app.js"])


if __name__ == "__main__":
    unittest.main()
