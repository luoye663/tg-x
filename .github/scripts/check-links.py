from pathlib import Path
import re
from urllib.parse import unquote, urlsplit

missing = []
for path in [Path("README.md"), *Path("docs").rglob("*.md")]:
    for link in re.findall(r"\]\(([^)\s]+)\)", path.read_text()):
        url = urlsplit(link)
        if not url.scheme and not url.netloc and url.path:
            if not (path.parent / unquote(url.path)).exists():
                missing.append(f"{path} → {link}")
if missing:
    raise SystemExit("\n".join(missing))
