import ast
import importlib.util
from pathlib import Path
import sys
import types
import unittest
from unittest.mock import patch


class Language(unittest.TestCase):
    def test_chinese_english_and_catalogue_coverage(self):
        root = Path(__file__).resolve().parents[1] / "plugin.video.cinebridge"
        language = ["en"]
        xbmc = types.SimpleNamespace(ISO_639_1=1, getLanguage=lambda _: language[0])
        with patch.dict(sys.modules, {"xbmc": xbmc}):
            spec = importlib.util.spec_from_file_location("language_test", root / "i18n.py")
            module = importlib.util.module_from_spec(spec); spec.loader.exec_module(module)
            self.assertEqual(module.tr("退出登录"), "Sign out")
            language[0] = "zh"
            self.assertEqual(module.tr("退出登录"), "退出登录")
            for path in sorted(root.glob("*.py")):
                if path.name == "i18n.py":
                    continue
                tree = ast.parse(path.read_text(encoding="utf-8"))
                used = {n.args[0].value for n in ast.walk(tree) if isinstance(n, ast.Call)
                        and isinstance(n.func, ast.Name) and n.func.id == "tr"
                        and n.args and isinstance(n.args[0], ast.Constant)}
                self.assertFalse(used - module._EN.keys(), path.name)

if __name__ == "__main__": unittest.main()
