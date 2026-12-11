from fastapi import APIRouter, Header

# family-hub-theme's themes (frontend/theme/VERSION); the page falls back to the first one
THEMES = ("aurora", "light", "pastel")

router = APIRouter(prefix="/api", tags=["viewer"])


@router.get("/viewer")
def viewer(x_hub_theme: str | None = Header(None)):
    """The theme the family hub picked for the person, when Brick Tidy runs behind its gate
    (family-hub deploy/brick-tidy), else null: the page then offers its own theme picker.

    Only cosmetic: behind the gate only the hub sets X-Hub-Theme (the gate drops a client's own);
    without the gate a client that sends one only changes its own colours."""
    return {"theme": x_hub_theme if x_hub_theme in THEMES else None}
