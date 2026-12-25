import os
import unittest
from unittest.mock import patch
from urllib.error import HTTPError

import edge
import privacy
import review


class Checks(unittest.TestCase):
    def test_privacy(self):
        self.assertTrue(privacy.sensitive("ghp" + "_" + "a" * 40))
        self.assertTrue(privacy.sensitive("https://" + ".".join(["192", "0", "2", "4"])))
        self.assertTrue(privacy.PRIVATE.search("docs/production-deploy.md"))
        self.assertTrue(privacy.PRIVATE.search("web/wrangler.toml"))
        self.assertFalse(privacy.sensitive("http://127.0.0.1:8888"))

    def test_coverage(self):
        patch_text = "@@ -2 +3,2 @@\n@@ -9 +10,0 @@\n@@ -11 +13 @@"
        lines = review.added(patch_text)
        self.assertEqual(lines, {3, 4, 13})
        profile = ("personal-agent/new.go:2.1,4.2 3 0\n"
                   "personal-agent/new.go:5.1,7.1 2 0\n"
                   "personal-agent/new.go:13.1,13.6 1 4\n")
        source = ["func send() {", "if err != nil {", "return err"] + [""] * 10
        hits, total, _, cases = review.plan("new.go", source, lines, review.coverage(profile)["new.go"])
        self.assertEqual((hits, total), (1, 4))
        self.assertIn("new.go:3  send", cases[0])
        self.assertIn("失败路径", cases[0])
        self.assertIn("if err != nil", cases[0])

    def test_adjacent_statement_does_not_decide_branch(self):
        source = ["func decode() {", "now := time.Now()", "if d.Decode(&row) != nil {", "return false"]
        result = review.plan("new.go", source, {4}, [(3, 4, 1, 0)])
        self.assertIn("截断 JSON", result[3][0])
        self.assertNotIn("时间边界", result[3][0])
        self.assertFalse(review.plan("new.go", source, {4}, [(3, 4, 1, 2)])[3])


    def test_review(self):
        result = review.plan("view.js", ["node.innerHTML = data"], {1}, [])
        self.assertIn("view.js:1", result[2][0])

    @patch.dict(os.environ, {"GH_MODELS_TOKEN": "synthetic"}, clear=True)
    def test_model_fallback(self):
        with patch("review.urllib.request.urlopen", side_effect=HTTPError("", 429, "", {}, None)):
            self.assertIn("429", review.model_review(["diff"]))

    def test_edge(self):
        with self.assertRaises(ValueError):
            edge.config("worker", "other.test", "example.test")
        settings = edge.config("worker", "chat.example.test", "example.test")
        self.assertFalse(settings["workers_dev"])
        self.assertTrue(settings["assets"]["run_worker_first"])
        with patch.dict(os.environ, {"GITHUB_EVENT_NAME": "pull_request"}, clear=True):
            with self.assertRaises(SystemExit):
                edge.main("deploy")
