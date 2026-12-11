def test_viewer_without_hub(client):
    assert client.get("/api/viewer").json() == {"theme": None}


def test_viewer_with_hub_theme(client):
    response = client.get("/api/viewer", headers={"X-Hub-Theme": "pastel"})
    assert response.json() == {"theme": "pastel"}


def test_viewer_ignores_unknown_theme(client):
    response = client.get("/api/viewer", headers={"X-Hub-Theme": "evil<script>"})
    assert response.json() == {"theme": None}


def test_theme_files_are_served(client):
    assert client.get("/theme/theme.css").status_code == 200
    assert client.get("/theme/theme-init.js").status_code == 200
    assert client.get("/theme/fonts/nunito-latin.woff2").status_code == 200


def test_app_files_are_revalidated(client):
    # Without it a browser may reuse an old index.html (without the theme) next to a new style.css after an update
    for path in ("/", "/index.html", "/style.css", "/theme/theme.css"):
        assert client.get(path).headers.get("cache-control") == "no-cache", path


def test_api_answers_keep_their_own_caching(client):
    assert "cache-control" not in client.get("/api/viewer").headers
