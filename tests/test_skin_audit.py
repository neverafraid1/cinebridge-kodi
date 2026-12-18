from pathlib import Path
import re
import struct
import unittest
import xml.etree.ElementTree as ET


ROOT = Path(__file__).resolve().parents[1]
ADDON = ROOT / "plugin.video.cinebridge"
SKIN_DIR = ADDON / "resources" / "skins" / "Default" / "1080i"
MEDIA_DIR = ADDON / "resources" / "skins" / "Default" / "media"


def png_size(path: Path) -> tuple[int, int]:
    with path.open("rb") as f:
        header = f.read(24)
    if len(header) < 24 or header[:8] != b"\x89PNG\r\n\x1a\n":
        raise ValueError(f"Not a PNG file: {path}")
    return struct.unpack(">II", header[16:24])


def parse_border(val: str) -> tuple[int, int, int, int]:
    parts = [int(x.strip()) for x in val.split(",") if x.strip()]
    if len(parts) == 1:
        b = parts[0]
        return b, b, b, b
    if len(parts) == 2:
        return parts[0], parts[1], parts[0], parts[1]
    if len(parts) == 4:
        return parts[0], parts[1], parts[2], parts[3]
    raise ValueError(f"Unexpected border spec: {val!r}")


def int_child(el: ET.Element, tag: str, default: int = 0) -> int:
    node = el.find(tag)
    if node is None or not node.text:
        return default
    t = node.text.strip()
    if t.lstrip("-").isdigit():
        return int(t)
    return default


class TestSkinAudit(unittest.TestCase):
    XML_FILES = ("CineBridge.xml", "CineBridgeOverlay.xml")

    def _trees(self):
        return {name: ET.parse(SKIN_DIR / name) for name in self.XML_FILES}

    def test_xml_well_formed(self):
        trees = self._trees()
        for name, tree in trees.items():
            self.assertEqual(tree.getroot().tag, "window", name)

    def test_textures_exist_and_borders_fit_exact_pill_heights(self):
        tex_tags = (
            "texture", "texturefocus", "texturenofocus", "texturebg",
            "midtexture", "texturesliderbar", "textureslidernib", "textureslidernibfocus",
        )
        for name, tree in self._trees().items():
            for ctrl in tree.getroot().iter("control"):
                cid = ctrl.attrib.get("id", "?")
                h = int_child(ctrl, "height", 0)
                w = int_child(ctrl, "width", 0)
                for tag in tex_tags:
                    el = ctrl.find(tag)
                    if el is None:
                        continue
                    for attr in ("diffuse", "fallback"):
                        extra = el.attrib.get(attr, "").strip()
                        if extra.endswith(".png") and "$" not in extra:
                            self.assertTrue(
                                (MEDIA_DIR / extra).is_file(),
                                f"{name} id={cid} {tag} {attr}={extra!r} missing",
                            )
                    tex = (el.text or "").strip()
                    if not tex.endswith(".png") or "$" in tex:
                        continue
                    path = MEDIA_DIR / tex
                    self.assertTrue(path.is_file(), f"{name} id={cid} {tag}={tex!r} missing")
                    pw, ph = png_size(path)
                    border = el.attrib.get("border")
                    if border:
                        bl, bt, br, bb = parse_border(border)
                        self.assertLessEqual(
                            bt + bb, ph,
                            f"{name} id={cid} {tex} vertical border {bt}+{bb} > png height {ph}",
                        )
                        self.assertLessEqual(
                            bl + br, pw,
                            f"{name} id={cid} {tex} horizontal border {bl}+{br} > png width {pw}",
                        )
                        if h:
                            self.assertLessEqual(
                                bt + bb, h,
                                f"{name} id={cid} {tex} vertical border {bt}+{bb} > ctrl height {h}",
                            )
                        if w:
                            self.assertLessEqual(
                                bl + br, w,
                                f"{name} id={cid} {tex} horizontal border {bl}+{br} > ctrl width {w}",
                            )
                        # Exact 1:1 pill / segmented-bar height guard (prevents pinched corners!)
                        if h and ("pill" in tex or tex.startswith("pb-seg-")):
                            self.assertEqual(
                                ph, h,
                                f"{name} id={cid} {tag}={tex} png height {ph} != ctrl height {h}",
                            )

        # Also verify every static pb-*.png referenced in Python exists
        py_pngs = set()
        for py in ADDON.glob("*.py"):
            py_pngs.update(re.findall(r"['\"](pb-[A-Za-z0-9_-]+\.png)['\"]", py.read_text("utf-8")))
        for png in sorted(py_pngs):
            self.assertTrue((MEDIA_DIR / png).is_file(), f"Python references missing PNG: {png}")

    def test_layout_slots_never_clip_at_base_or_zoomed_scale(self):
        for name, tree in self._trees().items():
            for layout_tag in ("itemlayout", "focusedlayout"):
                for fl in tree.getroot().iter(layout_tag):
                    sw = int(fl.attrib["width"])
                    sh = int(fl.attrib["height"])
                    # 1. Base 100% scale: EVERY direct or grouped child (including glow/tab indicators) must fit [0..sw, 0..sh]
                    def iter_leaf_controls(parent):
                        for c in parent.findall("control"):
                            if c.attrib.get("type") == "group":
                                yield from iter_leaf_controls(c)
                            else:
                                yield c
                    for leaf in iter_leaf_controls(fl):
                        l = int_child(leaf, "left", 0)
                        t = int_child(leaf, "top", 0)
                        w = int_child(leaf, "width", 0)
                        h = int_child(leaf, "height", 0)
                        if not w or not h:
                            continue
                        tex_el = leaf.find("texture")
                        tex = (tex_el.text or "").strip() if tex_el is not None else leaf.attrib.get("type", "")
                        self.assertGreaterEqual(l, 0, f"{name} {layout_tag}({sw}x{sh}) {tex} negative left={l}")
                        self.assertGreaterEqual(t, 0, f"{name} {layout_tag}({sw}x{sh}) {tex} negative top={t}")
                        self.assertLessEqual(l + w, sw, f"{name} {layout_tag}({sw}x{sh}) {tex} right={l+w} > {sw}")
                        self.assertLessEqual(t + h, sh, f"{name} {layout_tag}({sw}x{sh}) {tex} bottom={t+h} > {sh}")

                    if layout_tag != "focusedlayout":
                        continue
                    for grp in fl.findall("control"):
                        if grp.attrib.get("type") != "group":
                            continue
                        zoom_pct = 100.0
                        cx, cy = sw / 2.0, sh / 2.0
                        for anim in grp.findall("animation"):
                            if anim.attrib.get("effect") == "zoom":
                                end_val = float(anim.attrib.get("end", "100").split(",")[0])
                                if end_val > zoom_pct:
                                    zoom_pct = end_val
                                    c = anim.attrib.get("center", "")
                                    if "," in c:
                                        cx, cy = (float(v) for v in c.split(",")[:2])
                        if zoom_pct <= 100.0:
                            continue
                        scale = zoom_pct / 100.0
                        for child in grp.findall("control"):
                            l = int_child(child, "left", 0)
                            t = int_child(child, "top", 0)
                            w = int_child(child, "width", 0)
                            h = int_child(child, "height", 0)
                            if not w or not h:
                                continue
                            tex_el = child.find("texture")
                            tex = (tex_el.text or "").strip() if tex_el is not None else ""
                            if "shadow" in tex or "glow" in tex:
                                continue
                            x0 = cx + (l - cx) * scale
                            x1 = cx + (l + w - cx) * scale
                            y0 = cy + (t - cy) * scale
                            y1 = cy + (t + h - cy) * scale
                            self.assertGreaterEqual(
                                x0, -0.5,
                                f"{name} focusedlayout({sw}x{sh}) child {tex or child.attrib.get('type')} left clipped at zoom {zoom_pct}%: x0={x0:.1f}",
                            )
                            self.assertLessEqual(
                                x1, sw + 0.5,
                                f"{name} focusedlayout({sw}x{sh}) child {tex or child.attrib.get('type')} right clipped at zoom {zoom_pct}%: x1={x1:.1f} > {sw}",
                            )
                            self.assertGreaterEqual(
                                y0, -0.5,
                                f"{name} focusedlayout({sw}x{sh}) child {tex or child.attrib.get('type')} top clipped at zoom {zoom_pct}%: y0={y0:.1f}",
                            )
                            self.assertLessEqual(
                                y1, sh + 0.5,
                                f"{name} focusedlayout({sw}x{sh}) child {tex or child.attrib.get('type')} bottom clipped at zoom {zoom_pct}%: y1={y1:.1f} > {sh}",
                            )

    def test_unfocus_animations_not_blocked_by_hasfocus_condition(self):
        for name, tree in self._trees().items():
            for anim in tree.getroot().iter("animation"):
                if (anim.text or "").strip().lower() == "unfocus":
                    cond = anim.attrib.get("condition", "")
                    self.assertNotIn(
                        "Control.HasFocus(",
                        cond,
                        f"{name} UnFocus animation gated by Control.HasFocus() will never run on blur: {cond}",
                    )

    def test_no_mutually_exclusive_grid_cursor_conditional_slides(self):
        # Prevents Wall Focus Cursor / Detail Canvas overshoot & reverse-bounce regressions.
        pattern = re.compile(r"Integer\.IsEqual\(Container\(\d+\)\.(Column|Row),")
        for name, tree in self._trees().items():
            for ctrl in tree.getroot().iter("control"):
                hits = [
                    anim.attrib.get("condition", "")
                    for anim in ctrl.findall("animation")
                    if anim.attrib.get("effect") == "slide"
                    and (anim.text or "").strip().lower() == "conditional"
                    and pattern.search(anim.attrib.get("condition", ""))
                ]
                self.assertEqual(
                    hits, [],
                    f"{name} uses mutually-exclusive Integer.IsEqual Conditional slides instead of cumulative Integer.IsGreater: {hits[:2]}",
                )

    def test_focus_glow_always_behind_artwork_and_hollow_borders_use_infill_false(self):
        # 1. pb-focus-glow*.png has an opaque inner band covered by the card/poster:
        #    - NEVER use it as <texturefocus> on a <control type="button">
        #    - Inside <focusedlayout>, ALWAYS place it strictly before ListItem.Art(...)
        # 2. Any 9-sliced hollow frame/halo (pb-focus-glow*, pb-shadow, pb-card-border*, pb-wall-frame)
        #    MUST set infill="false" so center pixels never darken or paint over cards.
        hollow_prefixes = ("pb-focus-glow", "pb-shadow", "pb-card-border", "pb-wall-frame")
        for name, tree in self._trees().items():
            for ctrl in tree.getroot().iter("control"):
                cid = ctrl.attrib.get("id", "?")
                for tag in ("texture", "texturefocus", "texturenofocus"):
                    el = ctrl.find(tag)
                    if el is None:
                        continue
                    tex = (el.text or "").strip()
                    if tag in ("texturefocus", "texturenofocus") and tex.startswith("pb-focus-glow"):
                        self.fail(f"{name} button id={cid} uses {tex} as {tag} (draws solid inner band over surface)")
                    if el.attrib.get("border") and tex.startswith(hollow_prefixes):
                        self.assertEqual(
                            el.attrib.get("infill"), "false",
                            f"{name} id={cid} {tag}={tex} with border must set infill='false'",
                        )
            for fl in tree.getroot().iter("focusedlayout"):
                for grp in fl.findall("control"):
                    if grp.attrib.get("type") != "group":
                        continue
                    glow_idx = None
                    art_idx = None
                    for idx, child in enumerate(grp.findall("control")):
                        tex_el = child.find("texture")
                        tex = (tex_el.text or "").strip() if tex_el is not None else ""
                        if tex.startswith("pb-focus-glow"):
                            glow_idx = idx
                        elif "ListItem.Art(" in tex and art_idx is None:
                            art_idx = idx
                    if glow_idx is not None and art_idx is not None:
                        self.assertLess(
                            glow_idx, art_idx,
                            f"{name} focusedlayout({fl.attrib.get('width')}x{fl.attrib.get('height')}) draws pb-focus-glow on top of artwork",
                        )

    def test_monogram_initials_gated_on_empty_thumb(self):
        for name, tree in self._trees().items():
            for ctrl in tree.getroot().iter("control"):
                lbl = ctrl.find("label")
                if lbl is not None and "ListItem.Property(initials)" in (lbl.text or ""):
                    vis = ctrl.find("visible")
                    self.assertIsNotNone(vis, f"{name} initials label missing <visible> guard")
                    self.assertIn(
                        "String.IsEmpty(ListItem.Art(thumb))",
                        vis.text or "",
                        f"{name} initials label can bleed through faded portraits: {vis.text!r}",
                    )

    def test_xml_window_properties_have_python_writers(self):
        xml_props = set()
        for name in self.XML_FILES:
            txt = (SKIN_DIR / name).read_text("utf-8")
            for m in re.finditer(r"Window(?:\(\d+\))?\.Property\((pb\.[A-Za-z0-9_.]+)\)", txt):
                prop = m.group(1)
                # Rating slots pb.r0.* .. pb.r7.* are written dynamically via f"r{i}.*"
                if re.match(r"^pb\.r[0-7]\.", prop):
                    continue
                # Shelf properties pb.has100..pb.has420 and pb.110..pb.130
                if re.match(r"^pb\.(has)?(100|110|120|130|200|204|205|206|208|310|320|330|340|350|360|400|404|410|420)$", prop):
                    continue
                xml_props.add(prop)

        py_source = "\n".join(p.read_text("utf-8") for p in ADDON.glob("*.py"))
        written = set()
        for m in re.finditer(r"setProperty\(\s*['\"](pb\.[A-Za-z0-9_]+)['\"]", py_source):
            written.add(m.group(1))
        for m in re.finditer(r"\.text\(\s*['\"]([A-Za-z0-9_]+)['\"]", py_source):
            written.add("pb." + m.group(1))
        # Static label tuple initialized via `for key, label in (...): self.text(key, tr(label))`
        init_labels = re.search(r"for key, label in \((.*?)\):\s*self\.text\(key", py_source, re.S)
        if init_labels:
            for m in re.finditer(r"\(\s*['\"]([a-z0-9_]+)['\"]\s*,", init_labels.group(1)):
                written.add("pb." + m.group(1))

        missing = sorted(p for p in xml_props if p not in written)
        self.assertEqual(missing, [], f"XML references window properties never set in Python: {missing}")

    def test_centered_modal_and_version_pill_geometry_aligned(self):
        tree = self._trees()["CineBridge.xml"]
        root = tree.getroot()
        btn_311 = next(c for c in root.iter("control") if c.attrib.get("id") == "311")
        self.assertEqual(int_child(btn_311, "width"), 204)
        txt = (SKIN_DIR / "CineBridge.xml").read_text("utf-8")
        self.assertNotIn('end="188,0"', txt)
        self.assertGreaterEqual(txt.count('end="216,0"'), 3)
        for bucket in ("2", "3", "4", "5", "6", "6plus"):
            self.assertIn(
                f"String.IsEqual(Window.Property(pb.modal_anchor),center) + String.IsEqual(Window.Property(pb.modal_rows),{bucket})",
                txt,
            )

    def test_live_search_screen_geometry_and_controls(self):
        tree = self._trees()["CineBridge.xml"]
        root = tree.getroot()
        by_id = {c.attrib["id"]: c for c in root.iter("control") if "id" in c.attrib}
        for cid in ("400", "401", "402", "403", "404", "405", "410", "420"):
            self.assertIn(cid, by_id, f"Missing Search Screen control id={cid}")
        # 6x6 keypad: 6 * 66 = 396 x 396
        self.assertEqual(int_child(by_id["400"], "width"), 396)
        self.assertEqual(int_child(by_id["400"], "height"), 396)
        # 5-column poster grid: 5 * 270 = 1350
        self.assertEqual(int_child(by_id["420"], "width"), 1350)
        fl_420 = by_id["420"].find("focusedlayout")
        self.assertEqual(int(fl_420.attrib["width"]), 270)
        self.assertEqual(int(fl_420.attrib["height"]), 432)


if __name__ == "__main__":
    unittest.main()
