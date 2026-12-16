"""Display metadata shared by the full-screen browser and Kodi lists."""
import unicodedata
from i18n import tr


def identity(person):
    if person.get("tagKey"):
        return "key:" + person["tagKey"]
    if person.get("id"):
        return "id:" + str(person["id"])
    return "name:" + person["tag"]


def people(row, series):
    result, seen = [], set()
    for field, label in (("Role", "演员"), ("GuestStar", "客串"), ("Director", "导演"),
                         ("Writer", "编剧"), ("Producer", "制片人")):
        for entry in (row, series):
            if field == "Role" and not entry.get("fullCredits") and (row.get("fullCredits") or series.get("fullCredits")) and not any(
                    p.get("tagKey") for p in entry.get(field, [])):
                continue
            for person in entry.get(field, []):
                if not person.get("tag"):
                    continue
                role = person.get("role") or tr(label)
                key = (identity(person), field, role)
                if key not in seen:
                    seen.add(key)
                    result.append(dict(person, role=role, person=key[0] if entry.get("fullCredits") else ""))
    return result


def scores(entry):
    # Plex can send one provider both as a primary field and in Rating[].
    result = {}
    sources = list(entry.get("Rating", []))
    for name, kind in (("rating", "critic"), ("audienceRating", "audience")):
        if entry.get(name) and (entry.get(name + "Image") or not any(s.get("type") == kind for s in sources)):
            sources.append(dict(type=kind, image=entry.get(name + "Image", ""), value=entry[name]))
    for source in sources:
        value = source.get("value")
        if value is None:
            continue
        url = source.get("image", "")
        provider = url.partition("://")[0].lower()
        audience = source.get("type") == "audience"
        if provider == "rottentomatoes":
            icon = {"ripe": "fresh", "rotten": "rotten", "upright": "popcorn", "spilled": "spilled"}.get(
                url.rsplit(".", 1)[-1], "popcorn" if audience else "fresh")
            result["audience" if audience else "critic"] = (icon, f"{value * 10:.0f}%")
        elif provider in ("imdb", "themoviedb"):
            result[provider] = ("imdb" if provider == "imdb" else "tmdb", f"{value:.1f}")
        else:
            name = provider or ("audience" if audience else "critic")
            result[name] = ("audience" if audience else "critic", f"{value:.1f}")
    if entry.get("userRating"):
        result["user"] = ("star", f'{entry["userRating"]:.1f}')
    return result


def badges(row, series):
    values = scores(row)
    if series and series != row:
        # Keep episode and series ratings distinct when both are available.
        for key, (icon, value) in scores(series).items():
            values["series:" + key] = (icon, value)
    return [{"icon": "pb-" + icon + ".png", "title": value, "series": key.startswith("series:")}
            for key, (icon, value) in values.items()]


def quality(media):
    width, height = media.get("width", 0), media.get("height", 0)
    resolution = ("uhd" if width >= 3800 or height >= 2160 else "fhd" if width >= 1920 or height >= 1080
                  else "hd" if width >= 1280 or height >= 720 else "")
    dynamic = {"Dolby Vision": "dv", "HDR10+": "hdrplus", "HDR10": "hdr10",
               "HDR": "hdr", "HLG": "hlg"}.get(media.get("dynamicRange"), "")
    return tuple("pb-" + value + ".png" if value else "" for value in (resolution, dynamic))


def track_index(streams, kind, selected):
    if selected == "off" and kind == 3:
        return -1
    tracks = [s for s in streams if s["streamType"] == kind]
    # Kodi appends external subtitle files after embedded tracks.
    tracks.sort(key=lambda s: bool(s.get("external")))
    for index, stream in enumerate(tracks):
        if str(stream["id"]) == selected:
            return index
    raise ValueError("stream changed")

def visual_width(text):
    return sum(2 if unicodedata.east_asian_width(ch) in ("F", "W") else (1.35 if ch.isupper() else 1.05)
               for ch in text)


def short_plot(text, max_units=56, max_lines=3):
    # Explicit line breaks prevent Kodi from orphaning Latin words in CJK text.
    lines, line, width = [], "", 0
    for ch in text:
        units = 2 if unicodedata.east_asian_width(ch) in ("F", "W") else (1.35 if ch.isupper() else 1.05)
        if width + units > max_units:
            if len(lines) == max_lines - 1:
                return "[CR]".join(lines + [line.rstrip() + " …"]), True
            lines.append(line.rstrip())
            line, width = "", 0
        line += ch
        width += units
    return "[CR]".join(lines + [line.rstrip()]), False
