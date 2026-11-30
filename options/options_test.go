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

func TestParseOptionsHeader(t *testing.T) {
	header := NewDefault().Proto.Input.Header
	if header == nil {
		t.Fatal("default options should initialize the header")
	}
	if ParseOptions().Proto.Input.Header != nil {
		t.Fatal("parsed options should omit the untouched default header")
	}

	changed := ParseOptions(func(opts *Options) {
		opts.Proto.Input.Header.DataRow = DefaultDataRow + 1
	}).Proto.Input.Header
	if changed == nil || changed.DataRow != DefaultDataRow+1 {
		t.Fatal("parsed options should keep in-place header edits")
	}

	replaced := ParseOptions(func(opts *Options) {
		opts.Proto.Input.Header = header
	}).Proto.Input.Header
	if replaced != header {
		t.Fatal("parsed options should keep an explicitly supplied header")
	}
}
