package api

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
)

type brick struct {
	part  string
	color int
}

// missingMap is the missing list by part and color.
func (c *client) missingMap(pid any) map[brick]int {
	c.t.Helper()
	found := map[brick]int{}
	for _, m := range decode[[]missingLine](c.t, c.get(fmt.Sprintf("/api/projects/%v/missing", pid))) {
		found[brick{m.PartNum, m.ColorID}] = m.Missing
	}
	return found
}

type missingLine struct {
	PartNum   string  `json:"part_num"`
	PartName  string  `json:"part_name"`
	ColorID   int     `json:"color_id"`
	ColorName string  `json:"color_name"`
	ImgURL    *string `json:"img_url"`
	Missing   int     `json:"missing"`
}

func TestCreateProjectDefaultsNameAndCounts(t *testing.T) {
	project := newClient(t).newProject()
	if project["set_num"] != "1234-1" || project["name"] != "Test House" || project["parts_needed"] != 9.0 ||
		project["parts_missing"] != 9.0 {
		t.Error(project)
	}
}

func TestCreateProjectForUnknownSetFails(t *testing.T) {
	expect(t, newClient(t).post("/api/projects", `{"set_num": "9999"}`), 422,
		`{"detail":"Set 9999-1 has no inventory. Is the Rebrickable catalog imported?"}`)
}

func TestManualPartsReduceMissingList(t *testing.T) {
	c := newClient(t)
	pid := c.newProject()["id"]
	parts := fmt.Sprintf("/api/projects/%v/parts", pid)
	expect(t, c.post(parts, `{"part_num": "3003", "color_id": 0, "quantity": 2}`), 201, "")
	part := decode[object](t, c.post(parts, `{"part_num": "3001", "color_id": 4, "quantity": 3}`))

	missing := decode[[]missingLine](t, c.get(fmt.Sprintf("/api/projects/%v/missing", pid)))
	got := map[brick]int{}
	var red missingLine
	for _, m := range missing {
		got[brick{m.PartNum, m.ColorID}] = m.Missing
		if m.ColorID == 4 && m.PartNum == "3001" {
			red = m
		}
	}
	if want := (map[brick]int{{"3001", 4}: 1, {"3001", 71}: 1, {"973c01", 4}: 2}); !reflect.DeepEqual(got, want) {
		t.Error(got)
	}
	if red.PartName != "Brick 2 x 4" || red.ColorName != "Red" || red.ImgURL == nil ||
		*red.ImgURL != "https://example.com/3001-4.jpg" {
		t.Error(red)
	}

	expect(t, c.do("DELETE", fmt.Sprintf("%s/%v", parts, part["id"]), ""), 204, "")
	if got := c.missingMap(pid)[brick{"3001", 4}]; got != 4 {
		t.Error(got)
	}
}

func TestExtraPartsDoNotGoNegative(t *testing.T) {
	c := newClient(t)
	pid := c.newProject()["id"]
	expect(t, c.post(fmt.Sprintf("/api/projects/%v/parts", pid),
		`{"part_num": "3003", "color_id": 0, "quantity": 5}`), 201, "")
	if _, ok := c.missingMap(pid)[brick{"3003", 0}]; ok {
		t.Error("still missing")
	}
	project := decode[object](t, c.get(fmt.Sprintf("/api/projects/%v", pid)))
	if project["parts_present"] != 2.0 {
		t.Error(project)
	}
}

func TestDeleteProject(t *testing.T) {
	c := newClient(t)
	url := fmt.Sprintf("/api/projects/%v", c.newProject()["id"])
	expect(t, c.do("DELETE", url, ""), 204, "")
	expect(t, c.get(url), 404, `{"detail":"Project not found"}`)
}

// folders are the project's folders of photos and crops that exist.
func (c *client) folders(project object) (found []string) {
	c.t.Helper()
	for _, dir := range []string{c.server.Config.PhotosDir(), c.server.Config.CropsDir()} {
		name := filepath.Join(dir, id(project))
		if _, err := os.Stat(name); err == nil {
			found = append(found, name)
		} else if !errors.Is(err, os.ErrNotExist) {
			c.t.Fatal(err)
		}
	}
	return found
}

func TestDeletedProjectTakesItsPicturesAlong(t *testing.T) {
	c := newClient(t)
	project, other := c.newProject(), c.newProject()
	c.uploaded(project, "build", smallPhoto(t))
	c.uploaded(other, "build", smallPhoto(t))
	others := c.files(other)
	if len(c.folders(project)) != 2 || len(others) != 2 {
		t.Fatal(c.folders(project), others)
	}
	expect(t, c.do("DELETE", "/api/projects/"+id(project), ""), 204, "")
	if left := c.folders(project); left != nil {
		t.Error(left)
	}
	if now := c.files(other); !slices.Equal(now, others) {
		t.Error("the other project had", others, "and has", now)
	}
}

// A photo still being worked on when its project is deleted leaves nothing behind either.
func TestProjectDeletedDuringAnUpload(t *testing.T) {
	c := newClient(t)
	project := c.newProject()
	var once sync.Once
	c.set(func() {
		c.before = func() {
			once.Do(func() { expect(t, c.do("DELETE", "/api/projects/"+id(project), ""), 204, "") })
		}
	})
	expect(t, c.upload(project, "build", smallPhoto(t)), 404, `{"detail":"Project not found"}`)
	if left := c.folders(project); left != nil {
		t.Error(left)
	}
}

// The rest has no Python test: the answers are those the Python image gave to the same requests.

func TestProjectAnswersAsPythons(t *testing.T) {
	c := newClient(t)
	expect(t, c.get("/api/projects"), 200, `[]`)
	created := c.newProject()["created_at"]
	set := `{"set_num":"1234-1","name":"Test House","year":2020,"theme_id":1,"num_parts":7,` +
		`"img_url":"https://example.com/1234.jpg"}`
	project := fmt.Sprintf(`{"id":1,"name":"Test House","set_num":"1234-1","created_at":"%s","set":%s,`+
		`"parts_needed":9,"parts_present":0,"parts_missing":9,"pending_reviews":0}`, created, set)
	expect(t, c.get("/api/projects/1"), 200, project)
	expect(t, c.get("/api/projects"), 200, "["+project+"]")
	expect(t, c.get("/api/projects/1/parts"), 200, `[]`)
	want := `[{"part_num":"3001","part_name":"Brick 2 x 4","color_id":4,"color_name":"Red","color_rgb":"C91A09",` +
		`"img_url":"https://example.com/3001-4.jpg","needed":4,"present":0,"missing":4},` +
		`{"part_num":"3001","part_name":"Brick 2 x 4","color_id":71,"color_name":"Light Bluish Gray",` +
		`"color_rgb":"A0A5A9","img_url":null,"needed":1,"present":0,"missing":1},` +
		`{"part_num":"3003","part_name":"Brick 2 x 2","color_id":0,"color_name":"Black","color_rgb":"05131D",` +
		`"img_url":null,"needed":2,"present":0,"missing":2},` +
		`{"part_num":"973c01","part_name":"Torso Plain","color_id":4,"color_name":"Red","color_rgb":"C91A09",` +
		`"img_url":null,"needed":2,"present":0,"missing":2}]`
	expect(t, c.get("/api/projects/1/inventory"), 200, want)
	expect(t, c.get("/api/projects/1/missing"), 200, want)

	w := c.post("/api/projects/1/parts", `{"part_num":"nope","color_id":-7,"quantity":2.0,"source":"found"}`)
	part := decode[object](t, w)
	expect(t, w, 201, fmt.Sprintf(`{"id":1,"project_id":1,"part_num":"nope","color_id":-7,"quantity":2,`+
		`"source":"found","detection_id":null,"created_at":"%s"}`, part["created_at"]))
	w = c.post("/api/projects/1/parts", `{"part_num":"3001","color_id":4}`)
	part = decode[object](t, w)
	if part["quantity"] != 1.0 || part["source"] != "build" {
		t.Error(part)
	}
	// Newest first
	parts := decode[[]object](t, c.get("/api/projects/1/parts"))
	if len(parts) != 2 || parts[0]["id"] != 2.0 || parts[1]["id"] != 1.0 {
		t.Error(parts)
	}
}

func TestProjectNamesAndSetNumbers(t *testing.T) {
	c := newClient(t)
	for body, name := range map[string]string{
		`{"set_num":"  1234-1 ","name":""}`:                "Test House",
		`{"set_num":"1234","name":null,"extra":1}`:         "Test House",
		`{"set_num":"1234","name":"  Über <&> "}`:          "  Über <&> ",
		`{"set_num":"1234","name":"a\u0000b"}`:             "a\x00b",
		"\ufeff" + `{"set_num":"1234"}`:                    "Test House",
		`{"set_num":"9999","set_num":"1234","name":"two"}`: "two",
	} {
		w := c.post("/api/projects", body)
		if w.Code != 201 {
			t.Error(body, w.Code, w.Body.String())
			continue
		}
		if got := decode[object](t, w)["name"]; got != name {
			t.Errorf("%s: %q", body, got)
		}
	}
	expect(t, c.post("/api/projects", `{"set_num":" "}`), 422,
		`{"detail":"Set -1 has no inventory. Is the Rebrickable catalog imported?"}`)
}

func TestProjectsAreListedNewestFirst(t *testing.T) {
	c := newClient(t)
	for range 3 {
		c.newProject()
	}
	if _, err := c.server.DB.Exec("UPDATE projects SET created_at = '2030-01-01 00:00:00' WHERE id = 2"); err != nil {
		t.Fatal(err)
	}
	projects := decode[[]object](t, c.get("/api/projects"))
	if len(projects) != 3 || projects[0]["id"] != 2.0 || projects[1]["id"] != 3.0 || projects[2]["id"] != 1.0 {
		t.Error(projects)
	}
}

func TestAProjectWhoseSetLeftTheCatalog(t *testing.T) {
	c := newClient(t)
	c.newProject()
	for _, query := range []string{"DELETE FROM sets", "DELETE FROM inventories",
		"INSERT INTO photos (project_id, kind, path) VALUES (1, 'pile', 'photos/1/a.jpg')",
		"INSERT INTO detections (photo_id, crop_path) VALUES (1, 'crops/1/a.jpg'), (1, 'crops/1/b.jpg')",
		"UPDATE detections SET status = 'rejected' WHERE id = 2"} {
		if _, err := c.server.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	project := decode[object](t, c.get("/api/projects/1"))
	if project["set"] != nil || project["parts_needed"] != 0.0 || project["pending_reviews"] != 1.0 {
		t.Error(project)
	}
	expect(t, c.get("/api/projects/1/inventory"), 200, `[]`)
	expect(t, c.get("/api/projects/1/missing"), 200, `[]`)
	// Deleting takes photos and detections along
	expect(t, c.do("DELETE", "/api/projects/1", ""), 204, "")
	var left int
	if err := c.server.DB.QueryRow("SELECT (SELECT count(*) FROM photos) + (SELECT count(*) FROM detections)").
		Scan(&left); err != nil || left != 0 {
		t.Error(left, err)
	}
}

func TestIDsInThePath(t *testing.T) {
	c := newClient(t)
	c.newProject()
	statuses := map[int][]string{
		200: {"1", "1.0", "1.00", "+1", "01", "00_1", "%201", "1%20", "%091%0A"},
		404: {"-1", "0", "999", "1_000", "-0", "-1_0", "9223372036854775807"},
		422: {"abc", "1.5", "0x1", "1e0", "1.", ".0", "1__0", "_1", "1_", "%D9%A1", "-%201"},
		500: {"99999999999999999999", "9223372036854775808"},
	}
	for status, ids := range statuses {
		for _, id := range ids {
			if w := c.get("/api/projects/" + id); w.Code != status {
				t.Error(id, w.Code, w.Body.String())
			}
		}
	}
	for _, url := range []string{"/api/projects/x/inventory", "/api/projects/x/missing", "/api/projects/x/parts"} {
		expect(t, c.get(url), 422, "")
	}
	for _, url := range []string{"/api/projects/999/inventory", "/api/projects/999/missing", "/api/projects/999/parts"} {
		expect(t, c.get(url), 404, `{"detail":"Project not found"}`)
	}
	expect(t, c.do("DELETE", "/api/projects/x", ""), 422, "")
	expect(t, c.do("DELETE", "/api/projects/999", ""), 404, `{"detail":"Project not found"}`)
	expect(t, c.do("DELETE", "/api/projects/1/parts/x", ""), 422, "")
	expect(t, c.do("DELETE", "/api/projects/x/parts/1", ""), 422, "")
	expect(t, c.do("DELETE", "/api/projects/1/parts/999", ""), 404, `{"detail":"Part not found"}`)
	expect(t, c.do("DELETE", "/api/projects/999/parts/1", ""), 404, `{"detail":"Part not found"}`)
	w := c.do("DELETE", "/api/projects/1/parts/99999999999999999999", "")
	expect(t, w, 500, "Internal Server Error")
	if got := w.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Error(got)
	}
}

func TestAPartOfAnotherProjectStays(t *testing.T) {
	c := newClient(t)
	c.newProject()
	c.newProject()
	expect(t, c.post("/api/projects/1/parts", `{"part_num":"3001","color_id":4}`), 201, "")
	expect(t, c.do("DELETE", "/api/projects/2/parts/1", ""), 404, `{"detail":"Part not found"}`)
	expect(t, c.do("DELETE", "/api/projects/1/parts/1", ""), 204, "")
}

func TestRefusedBodies(t *testing.T) {
	c := newClient(t)
	c.newProject()
	refused := func(url string, status int, bodies ...string) {
		t.Helper()
		for _, body := range bodies {
			w := c.post(url, body)
			if w.Code != status {
				t.Error(url, body, w.Code, w.Body.String())
				continue
			}
			if status == 422 {
				if detail, ok := decode[object](t, w)["detail"].(string); !ok || detail == "" {
					t.Error(body, w.Body.String())
				}
			}
		}
	}
	refused("/api/projects", 422, "", "   ", "{}", "[1]", "null", "not json", `{"set_num":"1234"} x`,
		`{"set_num":""}`, `{"set_num":1234}`, `{"set_num":null}`, `{"set_num":"1234","name":5}`, `{"SET_NUM":"1234"}`)
	refused("/api/projects", 400, "\xff", `{"set_num":"1234","name":"`+"\xff"+`"}`)
	refused("/api/projects", 413, `{"set_num":"1234","name":"`+strings.Repeat("a", 2<<20)+`"}`)
	parts := "/api/projects/1/parts"
	refused(parts, 422, `{"color_id":4}`, `{"part_num":"3001"}`, `{"part_num":"","color_id":4}`,
		`{"part_num":"3001","color_id":null}`, `{"part_num":"3001","color_id":4.5}`,
		`{"part_num":"3001","color_id":true}`, `{"part_num":"3001","color_id":"4"}`,
		`{"part_num":"3001","color_id":1e300}`, `{"part_num":"3001","color_id":4,"quantity":0}`,
		`{"part_num":"3001","color_id":4,"quantity":-1}`, `{"part_num":"3001","color_id":4,"quantity":null}`,
		`{"part_num":"3001","color_id":4,"quantity":-99999999999999999999}`,
		`{"part_num":"3001","color_id":4,"source":null}`, `{"part_num":"3001","color_id":4,"source":"x"}`)
	refused(parts, 500, `{"part_num":"3001","color_id":99999999999999999999}`,
		`{"part_num":"3001","color_id":4,"quantity":99999999999999999999}`)
	// The body is checked before the project is looked up
	refused("/api/projects/999/parts", 422, `{}`)
	refused("/api/projects/999/parts", 404, `{"part_num":"3001","color_id":4}`)
	refused("/api/projects/x/parts", 422, `{"part_num":"3001","color_id":4}`)
	if parts := decode[[]object](t, c.get("/api/projects/1/parts")); len(parts) != 0 {
		t.Error(parts)
	}
}

func TestOnlyJSONContentTypesAreRead(t *testing.T) {
	c := newClient(t)
	for contentType, status := range map[string]int{
		"application/json": 201, "Application/JSON; charset=latin-1": 201, "application/x+json": 201,
		"": 422, "text/plain": 422, "text/json": 422, "application/x-www-form-urlencoded": 422,
	} {
		w := c.do("POST", "/api/projects", `{"set_num":"1234"}`, "Content-Type", contentType)
		if w.Code != status {
			t.Errorf("%q: %d %s", contentType, w.Code, w.Body.String())
		}
	}
}
