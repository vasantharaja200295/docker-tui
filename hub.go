package main

// This file finds images on Docker Hub. It uses the web API, because "docker search"
// shows only 100 images, and no versions.

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

type HubImage struct {
	Name        string `json:"repo_name"`
	Description string `json:"short_description"`
	Stars       int    `json:"star_count"`
	Downloads   int64  `json:"pull_count"`
	Official    bool   `json:"is_official"`
}

func (h *HubImage) page() string {
	if h.Official {
		return "https://hub.docker.com/_/" + h.Name
	}
	return "https://hub.docker.com/r/" + h.Name
}

// popular is what the page shows before the first search.
var popular = func() (list []*HubImage) {
	for _, p := range [][2]string{
		{"postgres", "PostgreSQL, an SQL database"},
		{"mysql", "MySQL, an SQL database"},
		{"mariadb", "MariaDB, an SQL database that works like MySQL"},
		{"mongo", "MongoDB, a document database"},
		{"redis", "Redis, a fast store for caches and queues"},
		{"valkey/valkey", "Valkey, an open source version of Redis"},
		{"rabbitmq", "RabbitMQ, a message queue"},
		{"elasticsearch", "Elasticsearch, a search engine"},
		{"nginx", "nginx, a web server and proxy"},
		{"caddy", "Caddy, a web server with automatic HTTPS"},
		{"adminer", "Adminer, a web page to look at SQL databases"},
		{"mongo-express", "A web page to look at MongoDB"},
		{"axllent/mailpit", "Mailpit, catches the emails that your app sends"},
		{"node", "Node.js, a base for your Dockerfile"},
		{"python", "Python, a base for your Dockerfile"},
		{"golang", "Go, a base for your Dockerfile"},
		{"alpine", "A very small Linux"},
		{"ubuntu", "Ubuntu Linux"},
	} {
		list = append(list, &HubImage{Name: p[0], Description: p[1], Official: !strings.Contains(p[0], "/")})
	}
	return list
}()

// hubPage is one part of the search result.
type hubPage struct {
	Count   int
	Next    string
	Results []*HubImage
}

func searchHub(text string, page int) (*hubPage, error) {
	found := &hubPage{}
	err := hubGet(fmt.Sprintf("search/repositories/?query=%s&page_size=100&page=%d", url.QueryEscape(text), page), found)
	slices.SortStableFunc(found.Results, func(a, b *HubImage) int {
		if a.Official != b.Official {
			if a.Official {
				return -1
			}
			return 1
		}
		return 0
	})
	return found, err
}

func hubGet(path string, result any) error {
	client := http.Client{Timeout: 20 * time.Second}
	res, err := client.Get("https://hub.docker.com/v2/" + path)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusTooManyRequests:
		return errors.New("Docker Hub got too many requests. Wait a minute, then try again.")
	case res.StatusCode != http.StatusOK:
		return fmt.Errorf("Docker Hub did not answer this request (%s).", res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(result); err != nil {
		return fmt.Errorf("cannot read the answer from Docker Hub: %w", err)
	}
	return nil
}

// countText makes large numbers short: 13416921702 is "13B".
func countText(n int64) string {
	for _, u := range []struct {
		size int64
		name string
	}{{1e9, "B"}, {1e6, "M"}, {1e3, "K"}} {
		if n >= u.size {
			return fmt.Sprintf("%d%s", n/u.size, u.name)
		}
	}
	return fmt.Sprint(n)
}

type hubTag struct {
	Name    string
	Updated time.Time `json:"last_updated"`
	Images  []struct {
		Architecture string
		OS           string
		Size         int64
	}
}

// size is the download size for this computer. It is 0 if the image does not work here.
func (t *hubTag) size() int64 {
	for _, i := range t.Images {
		if i.Architecture == runtime.GOARCH && i.OS == "linux" {
			return i.Size
		}
	}
	return 0
}

func sizeText(n int64) string {
	if n >= 1e9 {
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	}
	return fmt.Sprintf("%.0f MB", max(1, float64(n)/1e6))
}

// tagList is the versions of one image.
type tagList struct {
	query   string
	list    []*hubTag
	err     error
	loading bool
	index   int
}

func (t *tagList) current() *hubTag {
	if t == nil || t.index >= len(t.list) {
		return nil
	}
	return t.list[t.index]
}

func loadTags(image, query string) ([]*hubTag, error) {
	if !strings.Contains(image, "/") {
		image = "library/" + image
	}
	owner, name, _ := strings.Cut(image, "/")
	path := fmt.Sprintf("repositories/%s/%s/tags?page_size=100", url.PathEscape(owner), url.PathEscape(name))
	if query != "" {
		path += "&name=" + url.QueryEscape(query)
	}
	var page struct{ Results []*hubTag }
	if err := hubGet(path, &page); err != nil {
		return nil, err
	}
	sortTags(page.Results)
	return page.Results, nil
}

var (
	plainVersion = regexp.MustCompile(`^v?\d+(\.\d+)*$`)
	smallVersion = regexp.MustCompile(`^v?\d+(\.\d+)*-(alpine|slim)$`)
	versionPart  = regexp.MustCompile(`\d+`)
)

// sortTags puts the versions that most people use first: latest, 17, 16.4, 17-alpine.
// The others keep the order of Docker Hub: the newest first.
func sortTags(tags []*hubTag) {
	class := func(t *hubTag) int {
		switch {
		case t.Name == "latest":
			return 0
		case plainVersion.MatchString(t.Name):
			return 1
		case smallVersion.MatchString(t.Name):
			return 2
		}
		return 3
	}
	numbers := func(t *hubTag) (list []int) {
		for _, p := range versionPart.FindAllString(t.Name, -1) {
			n, _ := strconv.Atoi(p)
			list = append(list, n)
		}
		return list
	}
	slices.SortStableFunc(tags, func(a, b *hubTag) int {
		if c := cmp.Compare(class(a), class(b)); c != 0 || class(a) == 3 {
			return c
		}
		x, y := numbers(a), numbers(b)
		for i := range min(len(x), len(y)) {
			if x[i] != y[i] {
				return cmp.Compare(y[i], x[i])
			}
		}
		return cmp.Compare(len(x), len(y))
	})
}
