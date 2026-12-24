package api

import (
	"reflect"
	"testing"
)

func TestStatusAndSetSearch(t *testing.T) {
	c := newClient(t)
	expect(t, c.get("/api/status"), 200, `{"catalog_loaded":true}`)
	var found []any
	for _, s := range decode[[]object](t, c.get("/api/sets?q=house")) {
		found = append(found, s["set_num"])
	}
	if !reflect.DeepEqual(found, []any{"1234-1"}) {
		t.Error(found)
	}
	expect(t, c.get("/api/sets/nope"), 404, "")
	var names []any
	for _, color := range decode[[]object](t, c.get("/api/colors")) {
		names = append(names, color["name"])
	}
	if !reflect.DeepEqual(names, []any{"Black", "Light Bluish Gray", "Red"}) {
		t.Error(names)
	}
}

// The answers below are those the Python image gave to the same requests.

func TestSetsAndColorsAsPythonsAnswers(t *testing.T) {
	c := newClient(t)
	house := `{"set_num":"1234-1","name":"Test House","year":2020,"theme_id":1,"num_parts":7,` +
		`"img_url":"https://example.com/1234.jpg"}`
	for _, url := range []string{"/api/sets/1234", "/api/sets/1234-1", "/api/sets/%201234%20"} {
		expect(t, c.get(url), 200, house)
	}
	for _, url := range []string{"/api/sets?q=house", "/api/sets?q=%20house%20", "/api/sets?q=a&q=house",
		"/api/sets?&&q=house&x"} {
		expect(t, c.get(url), 200, "["+house+"]")
	}
	for _, url := range []string{"/api/sets?q=zzz", "/api/sets?q=ho+se", "/api/sets?q=%zz", "/api/sets?q=a;b",
		"/api/sets?q=&q=zz"} {
		expect(t, c.get(url), 200, `[]`)
	}
	for _, url := range []string{"/api/sets?q=", "/api/sets?q"} {
		if sets := decode[[]object](t, c.get(url)); len(sets) != 2 {
			t.Error(url, sets)
		}
	}
	expect(t, c.get("/api/sets"), 422, "")
	expect(t, c.get("/api/sets/identify"), 404, `{"detail":"Set not found"}`)
	expect(t, c.get("/api/colors"), 200, `[{"id":0,"name":"Black","rgb":"05131D","is_trans":0},`+
		`{"id":71,"name":"Light Bluish Gray","rgb":"A0A5A9","is_trans":0},`+
		`{"id":4,"name":"Red","rgb":"C91A09","is_trans":0}]`)
}

func TestUnknownPathsAndMethodsAsPython(t *testing.T) {
	c := newClient(t)
	for _, url := range []string{"/api", "/api/", "/api/nope", "/api/sets/", "/api/sets/1234/", "/api/sets/a%2Fb",
		"/api/projects/", "/api/status/", "/api/colors/", "//api/status", "/api//status", "/api/./status",
		"/api/x/../status", "/api/projects/1/parts/1", "/docs", "/openapi.json"} {
		expect(t, c.get(url), 404, `{"detail":"Not Found"}`)
	}
	expect(t, c.get("/api/%73tatus"), 200, "")
	for _, url := range []string{"/api/status", "/api/projects", "/api/projects/1", "/api/nope"} {
		w := c.do("HEAD", url, "")
		if w.Code != 404 {
			t.Error("HEAD", url, w.Code)
		}
	}
	refused := func(method, url string) {
		t.Helper()
		w := c.do(method, url, "")
		if w.Code != 405 || w.Body.String() != `{"detail":"Method Not Allowed"}` || w.Header().Get("Allow") != "GET, HEAD" {
			t.Error(method, url, w.Code, w.Body.String(), w.Header())
		}
	}
	for _, method := range []string{"PUT", "DELETE", "OPTIONS", "PATCH"} {
		for _, url := range []string{"/api/status", "/api/sets/identify", "/api/nope"} {
			refused(method, url)
		}
	}
	refused("POST", "/api/status")
	refused("POST", "/api/projects/1")
	refused("PUT", "/api/projects")
	refused("DELETE", "/api/projects/3/")
}
