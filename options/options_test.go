package options

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestProfilingDisabledByDefault(t *testing.T) {
	opts := NewDefault()
	if opts.Profiling {
		t.Fatal("profiling is enabled by default")
	}
}

func TestProfilingExcludedFromYAML(t *testing.T) {
	opts := NewDefault()
	opts.Profiling = true
	data, err := yaml.Marshal(opts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "profiling") {
		t.Fatalf("runtime profiling option was serialized:\n%s", data)
	}
}

func TestExplicitHeader(t *testing.T) {
	input := NewDefault().Proto.Input
	if input.Header == nil {
		t.Fatal("default options should initialize the header")
	}
	if input.ExplicitHeader() != nil {
		t.Fatal("the untouched default header should be implicit")
	}
	input.Header.DataRow = DefaultDataRow + 1
	if input.ExplicitHeader() != input.Header {
		t.Fatal("a customized header should be explicit")
	}
}
