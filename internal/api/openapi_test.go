package api

import (
	"bufio"
	"os"
	"sort"
	"strings"
	"testing"
)

// TestOpenAPIDocumentsEveryRouteAndNoPhantomRoute keeps the contract aligned
// with the Gin router. Path parameters are normalized from :id to {id}.
func TestOpenAPIDocumentsEveryRouteAndNoPhantomRoute(t *testing.T) {
	e := newAPIEnv(t)
	documented := readOpenAPIRoutes(t, "../../openapi/phase1.yaml")
	registered := map[string]bool{}
	for _, route := range e.engine.Routes() {
		registered[route.Method+" "+normalizeRoutePath(route.Path)] = true
	}
	for route := range registered {
		if !documented[route] {
			t.Errorf("route %s is not documented in openapi/phase1.yaml", route)
		}
	}
	for route := range documented {
		if !registered[route] {
			t.Errorf("openapi/phase1.yaml documents %s, which the router does not register", route)
		}
	}
}

func normalizeRoutePath(path string) string {
	parts := strings.Split(path, "/")
	for index, part := range parts {
		if strings.HasPrefix(part, ":") {
			parts[index] = "{" + strings.TrimPrefix(part, ":") + "}"
		}
	}
	return strings.Join(parts, "/")
}

func readOpenAPIRoutes(t *testing.T, path string) map[string]bool {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer file.Close()
	routes := map[string]bool{}
	inPaths := false
	current := ""
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "paths:" {
			inPaths = true
			continue
		}
		if !inPaths {
			continue
		}
		if line == "components:" {
			break
		}
		if strings.HasPrefix(line, "  /") && strings.HasSuffix(line, ":") {
			current = strings.TrimSuffix(strings.TrimSpace(line), ":")
			continue
		}
		if current == "" || !strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "      ") {
			continue
		}
		method := strings.TrimSuffix(strings.TrimSpace(line), ":")
		if index := strings.Index(method, ":"); index >= 0 {
			method = method[:index]
		}
		switch method {
		case "get", "post", "put", "patch", "delete":
			routes[strings.ToUpper(method)+" "+current] = true
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(routes) == 0 {
		t.Fatal("no OpenAPI routes were parsed")
	}
	names := make([]string, 0, len(routes))
	for route := range routes {
		names = append(names, route)
	}
	sort.Strings(names)
	t.Logf("documented %d routes", len(names))
	return routes
}
