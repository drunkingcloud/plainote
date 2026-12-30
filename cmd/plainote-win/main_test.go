package main

import (
	"bytes"
	"testing"
)

func TestParseCLIArgsMCPAliases(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantMCP  bool
		wantRO   bool
		wantDir  string
		wantPort int
	}{
		{
			name:    "flag -mcp",
			args:    []string{"-mcp"},
			wantMCP: true,
		},
		{
			name:    "flag -mcp -read-only",
			args:    []string{"-mcp", "-read-only"},
			wantMCP: true,
			wantRO:  true,
		},
		{
			name:    "subcommand mcp",
			args:    []string{"mcp"},
			wantMCP: true,
		},
		{
			name:    "subcommand mcp readonly",
			args:    []string{"mcp", "readonly"},
			wantMCP: true,
			wantRO:  true,
		},
		{
			name:    "subcommand mcp read-only",
			args:    []string{"mcp", "read-only"},
			wantMCP: true,
			wantRO:  true,
		},
		{
			name:    "subcommand mcp with -read-only and -data-dir",
			args:    []string{"mcp", "-read-only", "-data-dir", "/tmp/plainote"},
			wantMCP: true,
			wantRO:  true,
			wantDir: "/tmp/plainote",
		},
		{
			name:    "flags before subcommand mcp",
			args:    []string{"-data-dir", "/tmp/plainote", "mcp", "readonly"},
			wantMCP: true,
			wantRO:  true,
			wantDir: "/tmp/plainote",
		},
		{
			name:     "normal desktop mode",
			args:     []string{"-port", "19529", "-no-open"},
			wantMCP:  false,
			wantPort: 19529,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			cfg, err := parseCLIArgs(tc.args, &buf)
			if err != nil {
				t.Fatalf("parseCLIArgs(%v) unexpected error: %v", tc.args, err)
			}
			if cfg.mcp != tc.wantMCP || cfg.readOnly != tc.wantRO || cfg.dataDir != tc.wantDir || cfg.port != tc.wantPort {
				t.Fatalf("parseCLIArgs(%v) = %+v, want mcp=%v ro=%v dir=%q port=%d",
					tc.args, cfg, tc.wantMCP, tc.wantRO, tc.wantDir, tc.wantPort)
			}
		})
	}
}
