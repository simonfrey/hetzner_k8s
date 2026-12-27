"""Share images (Open Graph, 1200x630 PNG) for the pages of seo.py.

Left: the memberships and the number of shared studios. Right: a map drawn from
the studio dots, all of Germany or one city. Shared studios are neon, the other
studios grey.
"""
import io
import math
import os

from PIL import Image, ImageDraw, ImageFont

W, H = 1200, 630
SCALE = 2  # drawn twice as large and scaled down, for smooth dots
INK, VOLT, PAPER, GREY, DIM = "#111317", "#d7ff00", "#ffffff", "#a4a8b0", "#4a4f59"
FONTS = os.environ.get("GYMPASS_FONT_DIR") or os.path.join(os.path.dirname(__file__), "..", "web", "vendor", "fonts")
LEFT, TEXT_W = 64, 590  # text column
MAP = (680, 30, 1170, 600)


def _font(name, size):
    return ImageFont.truetype(os.path.join(FONTS, f"BarlowCondensed-{name}.ttf"), round(size * SCALE))


def _fit(text, name, size, width, smallest):
    """The largest font up to size in which text fits into width."""
    while size > smallest and _font(name, size).getlength(text) > width * SCALE:
        size -= 2
    return _font(name, size), size


def _wrap(text, font, width):
    lines, line = [], ""
    for word in text.split():
        new = f"{line} {word}".strip()
        if line and font.getlength(new) > width * SCALE:
            lines.append(line)
            line = word
        else:
            line = new
    return [*lines, line]


def _bounds(points):
    """Bounding box without the outermost 2 % on each side (stray coordinates)."""
    k = len(points) // 50
    lat, lng = sorted(p[0] for p in points), sorted(p[1] for p in points)
    return lat[k], lat[-1 - k], lng[k], lng[-1 - k]


def _dots(d, back, front, bounds):
    south, north, west, east = bounds
    stretch = math.cos(math.radians((south + north) / 2))
    x0, y0, x1, y1 = MAP
    scale = min((x1 - x0) / max((east - west) * stretch, 1e-3), (y1 - y0) / max(north - south, 1e-3))
    cx, cy = (x0 + x1) / 2, (y0 + y1) / 2

    def draw(points, r, fill, outline=None):
        seen = set()
        for lat, lng in points:
            x = cx + (lng - (west + east) / 2) * stretch * scale
            y = cy - (lat - (south + north) / 2) * scale
            key = (round(x / 3), round(y / 3))  # no need to draw dots on top of each other
            if key in seen or not (x0 - 12 <= x <= W + r and -r <= y <= H + r):
                continue
            seen.add(key)
            d.ellipse([(x - r) * SCALE, (y - r) * SCALE, (x + r) * SCALE, (y + r) * SCALE], fill=fill, outline=outline,
                      width=SCALE)

    big = 9 if len(front) < 150 else 6 if len(front) < 800 else 4
    draw(back, 2.2 if big < 9 else 4, DIM)
    draw(front, big, VOLT, INK)


def render(*, title, number, caption, back, front, bounds=None):
    """PNG bytes. title: up to two memberships or one sentence; back, front: [(lat, lng)]."""
    img = Image.new("RGB", (W * SCALE, H * SCALE), INK)
    d = ImageDraw.Draw(img)
    if front or back:
        _dots(d, back, front, bounds or _bounds(front + back))

    def text(x, y, s, font, fill):
        d.text((x * SCALE, y * SCALE), s, font=font, fill=fill, anchor="ls")

    brand = _font("Black", 34)
    bw = brand.getlength("GEMEINSAM TRAINIEREN") / SCALE
    d.rectangle([LEFT * SCALE, 52 * SCALE, (LEFT + bw + 24) * SCALE, 98 * SCALE], fill=VOLT)
    text(LEFT + 12, 87, "GEMEINSAM TRAINIEREN", brand, INK)

    y = 178
    if len(title) == 2:
        for i, line in enumerate(title):
            line = ("" if i == 0 else "+ ") + line.upper()
            font, size = _fit(line, "Black", 66, TEXT_W, 36)
            text(LEFT, y, line, font, PAPER)
            y += 68
    else:
        font = _font("Black", 66)
        for line in _wrap(title[0].upper(), font, TEXT_W):
            text(LEFT, y, line, font, PAPER)
            y += 62
    font, size = _fit(number, "Black", 210 if len(title) == 2 else 140, TEXT_W, 80)
    y += size * 0.66
    text(LEFT - 4, y, number, font, VOLT)
    font, _ = _fit(caption, "SemiBold", 48, TEXT_W, 28)
    text(LEFT, y + 56, caption, font, PAPER)
    text(LEFT, 588, "simon-frey.com/gemeinsam-trainieren", _font("SemiBold", 32), GREY)

    out = io.BytesIO()
    img.resize((W, H), Image.LANCZOS).quantize(128, dither=Image.Dither.NONE).save(out, "PNG", optimize=True)
    return out.getvalue()
