package fold

import "testing"

func TestParseToolInputMetadata(t *testing.T) {
	body := []byte(`{"file_path":"/tmp/context/abcdef012345abcdef012345.txt","offset":12,"limit":34,"command":"cat x","url":"http://x/context/read?archive=a"}`)
	got := ParseToolInputJSON(body, Span{Start: 0, End: len(body)})
	if got.FilePath != "/tmp/context/abcdef012345abcdef012345.txt" || got.Offset != 12 || got.Limit != 34 ||
		got.Command != "cat x" || got.URL != "http://x/context/read?archive=a" {
		t.Fatalf("ParseToolInputJSON = %+v", got)
	}
	encoded := []byte(`"{\"file_path\":\"/repo/main.go\",\"limit\":99}"`)
	args := ParseToolInputArguments(encoded, Span{Start: 0, End: len(encoded)})
	if args.FilePath != "/repo/main.go" || args.Limit != 99 {
		t.Fatalf("ParseToolInputArguments = %+v", args)
	}
	rawJSON := []byte(`{"command":"sed -n '1,3p' a.txt"}`)
	raw := ParseToolInputArguments(rawJSON, Span{Start: 0, End: len(rawJSON)})
	if raw.Command != "sed -n '1,3p' a.txt" {
		t.Fatalf("raw arguments = %+v", raw)
	}
	free := ParseToolInputArguments([]byte(`"cat /a/b.txt"`), Span{Start: 0, End: 14})
	if free.Command != "cat /a/b.txt" {
		t.Fatalf("freeform arguments = %+v", free)
	}
}

func TestArchiveReadbackAssociationIsOwnedAndReadOnly(t *testing.T) {
	dir := t.TempDir()
	e := &Engine{archive: NewArchiveStore(dir, 0, 0)}
	owned := map[string]struct{}{"abcdef012345abcdef012345.txt": {}}
	archivePath := dir + "/abcdef012345abcdef012345.txt"

	match := func(name, input, command, url, contextID string) (string, bool) {
		req := Request{ContextID: contextID}
		return e.archiveReadbackMatch(req, owned, Result{ToolName: name, ToolInput: ToolInput{
			FilePath: input, Command: command, URL: url,
		}})
	}
	if name, ok := match("Read", archivePath, "", "", ""); !ok || name != "abcdef012345abcdef012345.txt" {
		t.Fatalf("Read of owned archive not matched: %q %v", name, ok)
	}
	if _, ok := match("Write", archivePath, "", "", ""); ok {
		t.Fatal("Write tool was treated as a read-back")
	}
	if _, ok := match("Read", "/tmp/other/abcdef012345abcdef012345.txt", "", "", ""); ok {
		t.Fatal("path outside the archive directory was matched")
	}
	if _, ok := match("Bash", "", "cat '"+archivePath+"'", "", ""); !ok {
		t.Fatal("cat of owned archive not matched")
	}
	if _, ok := match("Bash", "", "sed -n '1,5p' "+archivePath, "", ""); !ok {
		t.Fatal("sed range read not matched")
	}
	if _, ok := match("Bash", "", "echo "+archivePath, "", ""); ok {
		t.Fatal("non-reader shell command was matched")
	}
	if _, ok := match("Bash", "", "cat /tmp/other/abcdef012345abcdef012345.txt", "", ""); ok {
		t.Fatal("shell read outside archive directory was matched")
	}
	q := "offset=0&limit=10&archive=abcdef012345abcdef012345.txt"
	if _, ok := match("WebFetch", "", "", "/context/read?"+q, ""); !ok {
		t.Fatal("relative read-back URL not matched")
	}
	if _, ok := match("WebFetch", "", "", "http://127.0.0.1/other?"+q, ""); ok {
		t.Fatal("non read-back URL path was matched")
	}
	if _, ok := match("Bash", "", "curl -s 'http://127.0.0.1/p/tok/context/read?"+q+"'", "", ""); !ok {
		t.Fatal("curl read-back URL not matched")
	}
	if _, ok := match("Bash", "", "curl -o out 'http://127.0.0.1/p/tok/context/read?"+q+"'", "", ""); ok {
		t.Fatal("curl writing to a file was matched")
	}
	if _, ok := match("WebFetch", "", "", "/context/read?"+q+"&conversation_id=other", "mine"); ok {
		t.Fatal("cross-conversation read-back URL was matched")
	}
	if _, ok := match("WebFetch", "", "", "/context/read?"+q, "mine"); ok {
		t.Fatal("missing conversation_id was matched for a scoped conversation")
	}
	if _, ok := match("WebFetch", "", "", "/context/read?archive=ffffffff012345abcdef012345.txt", ""); ok {
		t.Fatal("unowned archive was matched")
	}
}
