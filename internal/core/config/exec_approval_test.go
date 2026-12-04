package config

import (
	"strings"
	"testing"
)

// The per-node exec policy is a security setting, so these pin the three ways it
// could silently stop being effective: the YAML key not being read, an unknown
// value being stored verbatim, and the template dropping the section on the next
// save.

func TestControlNodeExecApprovalFromYAML(t *testing.T) {
	file := ConfigFile{Control: ControlSection{Nodes: []ControlNodeSection{
		{ID: "node-a", ExecApproval: " trusted "},
		{ID: "node-b", ExecApproval: "review"},
		{ID: "node-c"},
	}}}
	nodes := controlNodesFromConfigFile(file)
	if len(nodes) != 3 {
		t.Fatalf("expected three nodes, got %+v", nodes)
	}
	if nodes[0].ExecApproval != "trusted" {
		t.Errorf("exec_approval was not trimmed/read: %q", nodes[0].ExecApproval)
	}
	if nodes[1].ExecApproval != "review" {
		t.Errorf("exec_approval = %q, want review", nodes[1].ExecApproval)
	}
	// A node that declares nothing must stay empty here: the CONFIG layer records
	// "not declared", and the registry is what turns that into approve. Filling in
	// a default here would make an absent key look like a deliberate choice and
	// overwrite whatever the owner picked in the Nodes panel.
	if nodes[2].ExecApproval != "" {
		t.Errorf("an undeclared node must not get a config value, got %q", nodes[2].ExecApproval)
	}
}

func TestControlNodeExecApprovalIsStoredAndReloaded(t *testing.T) {
	// The settings API and the config writer both go through this path; without
	// support here the field would be dropped on the next save.
	raw := strings.Join([]string{
		"- id: node-a",
		"  exec_approval: trusted",
		"- id: node-b",
		"  exec_approval: not-a-real-policy",
	}, "\n")
	sections := asControlNodeSections(raw)
	if len(sections) != 2 {
		t.Fatalf("expected two sections, got %+v", sections)
	}
	if sections[0].ExecApproval != "trusted" {
		t.Errorf("exec_approval lost in round trip: %q", sections[0].ExecApproval)
	}
	// Unknown values are carried through VERBATIM rather than rejected here: the
	// normalisation that matters happens in noderegistry (which owns the value
	// set), and dropping the line silently would hide the operator's typo.
	if sections[1].ExecApproval != "not-a-real-policy" {
		t.Errorf("an unknown value must survive the round trip for the registry to normalise, got %q", sections[1].ExecApproval)
	}
}

func TestControlNodeExecApprovalReachesResolvedConfig(t *testing.T) {
	cfg := resolveConfigFile(
		ConfigFile{Control: ControlSection{Nodes: []ControlNodeSection{
			{ID: "node-a", ExecApproval: "review"},
		}}},
		"", "", "", "", "", "", "", "",
	)
	if len(cfg.Control.Nodes) != 1 {
		t.Fatalf("expected one resolved node, got %+v", cfg.Control.Nodes)
	}
	if cfg.Control.Nodes[0].ExecApproval != "review" {
		t.Fatalf("exec_approval did not reach the resolved config: %q", cfg.Control.Nodes[0].ExecApproval)
	}
}
