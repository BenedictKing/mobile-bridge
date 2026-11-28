import unittest
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import urljoin, urlsplit


class ScriptTags(HTMLParser):
    def __init__(self):
        super().__init__()
        self.scripts = []

    def handle_starttag(self, tag, attrs):
        if tag == "script":
            self.scripts.append(dict(attrs))


class TeamShellTests(unittest.TestCase):
    def test_ordered_team_entrypoints(self):
        root = Path(__file__).resolve().parents[1]
        for index, page in (
            ("web/index.html", "https://demo.invalid/"),
            ("site/demo-product/web/index.html", "https://demo.invalid/project/demo-product/web/index.html"),
        ):
            with self.subTest(index=index):
                document = ScriptTags()
                document.feed((root / index).read_text(encoding="utf-8"))
                document.close()
                entries = []
                for script in document.scripts:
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
