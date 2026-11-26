package main

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/prusa3d/prusa-connect/sdk/manifest"
)

// module.yaml carries the driver block the code describes, because the host
// reads the dialect and the baseline from the install and never from the
// running process (ADR-20261123-sat rule 3). `make describe` writes it.
func TestTheManifestSaysWhatTheDriverIs(t *testing.T) {
	t.Parallel()

	document, err := os.ReadFile("module.yaml")
	if err != nil {
		t.Fatal(err)
	}

	held, err := manifest.Parse("module.yaml", document, yaml.Unmarshal)
	if err != nil {
		t.Fatal(err)
	}

	var described bytes.Buffer

	if err = describeTo(&described); err != nil {
		t.Fatal(err)
	}

	var want block
	if err = json.Unmarshal(described.Bytes(), &want); err != nil {
		t.Fatal(err)
	}

	var read block
	if err = json.Unmarshal(held.Driver.Dialect, &read.Dialect); err != nil {
		t.Fatal(err)
	}

	if err = json.Unmarshal(held.Driver.Baseline, &read.Baseline); err != nil {
		t.Fatal(err)
	}

	got, _ := json.Marshal(read)
	wanted, _ := json.Marshal(want)

	if !bytes.Equal(got, wanted) {
		t.Fatal("module.yaml's driver block differs from the code: run make describe")
	}

	if held.Version != version || held.Name != name {
		t.Fatalf("module.yaml is %s %s and the code says %s %s", held.Name, held.Version, name, version)
	}
}
