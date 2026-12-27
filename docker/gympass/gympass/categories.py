"""Map each provider's activity labels onto one small shared category set."""
import re

CATEGORIES = {
    "gym": "Fitnessstudio",
    "yoga": "Yoga & Pilates",
    "swim": "Schwimmen",
    "climb": "Klettern & Bouldern",
    "martial": "Kampfsport & Boxen",
    "dance": "Tanzen",
    "wellness": "Wellness & sauna",
    "racket": "Tennis, Squash & Co.",
    "cycling": "Cycling",
    "outdoor": "Outdoor & Laufen",
    "ems": "EMS",
    "health": "Physio & Gesundheit",
}

_RULES = [
    ("ems", r"\bems\b|ems_studio"),
    ("climb", r"boulder|klettern|climb"),
    ("swim", r"swim|schwimm|pool|aqua|bad\b|baeder|bäder"),
    ("yoga", r"yoga|pilates|barre|reformer"),
    ("martial", r"martial|box|kampf|karate|judo|jiu|mma|kickbox|taekwon|krav|thai|kung|aikido|fight"),
    ("dance", r"dance|tanz|ballet|salsa|bachata|zouk|zumba|twerk|reggaeton|hip ?hop|pole"),
    ("wellness", r"wellness|sauna|spa\b|massage|relax|therme|float"),
    ("racket", r"racket|tennis|squash|padel|badminton|tischtennis|table tennis|pickleball"),
    ("cycling", r"cycl|spinning|indoor ?bike|rad\b"),
    ("outdoor", r"outdoor|running|laufen|lauf\b|bootcamp|run club|hiking|kanu|sup\b|paddel"),
    ("health", r"physio|rehab|medical|therapy|therap|praevention|prevention|gesundheit|osteo"),
    ("gym", r"\bgym\b|fitness|musculation|kraft|crossfit|cross_training|hyrox|circuit|functional|strength|personal"),
]
_COMPILED = [(k, re.compile(p, re.I)) for k, p in _RULES]


def categorize(*texts):
    blob = " ".join(t for t in texts if t).replace("_", " ").replace("-", " ")
    return sorted({k for k, rx in _COMPILED if rx.search(blob)})
