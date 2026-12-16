package checkselect

import (
	"slices"
	"strings"
	"testing"
)

const metadataFixture = `{"currentWorkspace":{"checks":{
"definitions":[
{"identifier":"module","name":"module","kind":"MODULE"},
{"identifier":"name","name":"name","kind":"NAME"},
{"identifier":"GoModules","name":"go-module","kind":"COLLECTION"},
{"identifier":"GoPackages","name":"go-package","kind":"COLLECTION"},
{"identifier":"GoTests","name":"go-test","kind":"COLLECTION"}],
"selection":{"items":[
{"path":["go","modules","packages","tests","test"],"dimensionKeys":[
{"dimension":"module","key":"go"},{"dimension":"GoModules","key":"."},
{"dimension":"GoPackages","key":"internal/a"},{"dimension":"GoTests","key":"TestUnique"},{"dimension":"name","key":"test"}]},
{"path":["go","modules","packages","tests","test"],"dimensionKeys":[
{"dimension":"module","key":"go"},{"dimension":"GoModules","key":"."},
{"dimension":"GoPackages","key":"internal/b"},{"dimension":"GoTests","key":"TestOther"},{"dimension":"name","key":"test"}]},
{"path":["release","version"],"dimensionKeys":[{"dimension":"module","key":"release"},{"dimension":"name","key":"version"}]}
]}}}}`

func TestMetadataRetainsParentsAndCheckIdentity(t *testing.T) {
	t.Parallel()
	links, err := (Descriptions{}).MetadataLinks([]byte(metadataFixture))
	const root = "dag+check://go/modules/packages/tests/test"
	want := []string{root + "?go-module=.&go-package=internal/a&go-test=TestUnique", root + "?go-module=.&go-package=internal/b&go-test=TestOther", "dag+check://release/version"}
	if err != nil || !slices.Equal(links, want) {
		t.Fatalf("links %q, error %v", links, err)
	}
	plan := Depth(BreadthResult{Collections: []Root{{Link: root, Links: links[:2], Collection: true}}})
	hierarchy := plan.Collections[0].Hierarchy
	if len(hierarchy) != 3 || hierarchy[1].Level != "go-package" || hierarchy[1].Links != 2 || hierarchy[0].Offered != broadReason {
		t.Fatalf("hierarchy %+v", hierarchy)
	}
	packages := cutLinks(links[:2], 2)
	if !slices.Equal(packages, []string{root + "?go-module=.&go-package=internal/a", root + "?go-module=.&go-package=internal/b"}) || Covered(packages, links) != 2 {
		t.Fatalf("packages %q", packages)
	}
}

func TestMetadataRejectsIncompleteListings(t *testing.T) {
	t.Parallel()
	for _, data := range []string{"", "{}", `{"currentWorkspace":{"checks":{"selection":{"items":null}}}}`, `{"currentWorkspace":{"checks":{"selection":{"items":[{"path":["test"]}]}}}}`, strings.Replace(metadataFixture, `"GoTests","name":"go-test","kind":"COLLECTION"`, `"Unknown","name":"go-test","kind":"COLLECTION"`, 1), strings.Replace(metadataFixture, `["release","version"]`, `[]`, 1)} {
		if links, err := (Descriptions{}).MetadataLinks([]byte(data)); err == nil || links != nil {
			t.Fatalf("partial metadata accepted: %q, %v", links, err)
		}
	}
	if links, err := (Descriptions{}).MetadataLinks([]byte(`{"currentWorkspace":{"checks":{"selection":{"items":[]}}}}`)); err != nil || len(links) != 0 {
		t.Fatalf("empty listing: %q, %v", links, err)
	}
}

func TestMetadataKeepsEmptyKeysAndAmbiguousDimensionNames(t *testing.T) {
	t.Parallel()
	data := strings.ReplaceAll(metadataFixture, `"name":"go-test"`, `"name":"go-package"`)
	data = strings.ReplaceAll(data, `"key":"internal/a"`, `"key":""`)
	links, err := (Descriptions{}).MetadataLinks([]byte(data))
	if err != nil || !strings.Contains(links[0], "GoPackages=&GoTests=TestUnique") {
		t.Fatalf("links %q, error %v", links, err)
	}
	packages := cutLinks(links[:2], 2)
	if Covered(packages, links) != 2 || !strings.HasSuffix(packages[0], "GoPackages=") {
		t.Fatalf("empty parent key lost: %q", packages)
	}
	for _, link := range []string{"dag+check://?name=test&!go-package", "unknown://check?item=a&part=b"} {
		if parent, ok := parentLink(link); ok {
			t.Fatalf("opaque selector %s narrowed to %s", link, parent)
		}
	}
}

func TestMetadataEscapesKeysWithoutFormEncoding(t *testing.T) {
	t.Parallel()
	data := strings.Replace(metadataFixture, "TestUnique", "space + &amp=#?!", 1)
	links, err := (Descriptions{}).MetadataLinks([]byte(data))
	if err != nil || !strings.Contains(links[0], "go-test=space%20%2B%20%26amp%3D%23%3F%21") {
		t.Fatalf("links %q, error %v", links, err)
	}
}
