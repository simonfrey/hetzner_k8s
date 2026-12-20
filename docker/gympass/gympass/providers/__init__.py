"""Each provider module has fetch() -> {"plans": [...], "venues": [...]}.

A venue is {"id", "name", "lat", "lng", "city", "plans": bitmask over the
provider's plan list, "addr", "cats", "url"}.
"""
from . import classpass, epassi, usc, wellhub, wellpass

ALL = {"usc": usc, "wellpass": wellpass, "wellhub": wellhub, "epassi": epassi, "classpass": classpass}
