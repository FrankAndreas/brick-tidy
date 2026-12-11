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
