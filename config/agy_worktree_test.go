package config

import "testing"

func TestParseAgyProviderAndWorktreeConfig(t *testing.T) {
	tomlPayload := `
mode = "supervised"

[routing.defaults]
provider = "agy"
model = "gemini-4-neon-xhigh"

[agents.agy]
args = ["--no-server"]

[worktree]
skip_dep_install = true
post_create = "./scripts/worktree.sh bootstrap \"$NOODLE_WORKTREE_NAME\""
post_merge = "echo merged"
`

	cfg, validation, err := parseAndValidateForTest(tomlPayload)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !validation.CanSpawn() {
		t.Fatalf("unexpected fatals: %#v", validation.Fatals())
	}
	if cfg.Routing.Defaults.Provider != "agy" {
		t.Fatalf("provider = %q, want agy", cfg.Routing.Defaults.Provider)
	}
	if !cfg.Worktree.SkipDepInstall {
		t.Fatal("expected worktree.skip_dep_install=true")
	}
	if cfg.Worktree.PostCreate == "" || cfg.Worktree.PostMerge != "echo merged" {
		t.Fatalf("unexpected worktree config: %#v", cfg.Worktree)
	}
	if len(cfg.Agents.Agy.Args) != 1 || cfg.Agents.Agy.Args[0] != "--no-server" {
		t.Fatalf("unexpected agy args: %#v", cfg.Agents.Agy.Args)
	}
}

func parseAndValidateForTest(payload string) (Config, ValidationResult, error) {
	cfg, diags, err := parseWithDiagnostics([]byte(payload))
	if err != nil {
		return Config{}, ValidationResult{}, err
	}
	val := Validate(cfg)
	val.Diagnostics = append(diags, val.Diagnostics...)
	return cfg, val, nil
}
