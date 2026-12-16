package verify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestVyperManifestIntegrity(t *testing.T) {
	root := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(root, 0700) })
	file := filepath.Join(root, "packages.zip")
	raw := []byte("package fixture")
	if err := os.WriteFile(file, raw, 0444); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	m := vyperWASMManifest{Schema: vyperPackageSchema, Pyodide: "0.29.5", Python: "3.13.2", Files: []vyperWASMFile{{Path: "packages.zip", SHA256: hex.EncodeToString(sum[:])}}}
	encoded, _ := json.Marshal(m)
	digest := sha256.Sum256(encoded)
	if err := os.WriteFile(filepath.Join(root, "package-manifest.json"), encoded, 0444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0555); err != nil {
		t.Fatal(err)
	}
	if _, _, err := validateVyperWASMTree(root, "package-manifest.json", digest); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := validateVyperWASMTree(root, "package-manifest.json", digest); err == nil {
		t.Fatal("accepted writable package")
	}
	if err := os.WriteFile(file, []byte("tampered"), 0444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0444); err != nil {
		t.Fatal(err)
	}
	if _, _, err := validateVyperWASMTree(root, "package-manifest.json", digest); err == nil {
		t.Fatal("accepted tampered package")
	}
}

func copyWASMTestTree(t *testing.T, source string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
			if err == nil && e.IsDir() {
				return os.Chmod(p, 0700)
			}
			return err
		})
	})
	if err := filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			return os.Chmod(p, 0555)
		}
		return os.Chmod(p, 0444)
	}); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// newVyperTestHost stages isolated executor and shared runtime files. Callers
// select the package or catalog before running the startup checks.
func newVyperTestHost(t *testing.T) *VyperCompiler {
	t.Helper()
	path := os.Getenv("VYPER_EXECUTOR_TEST_PATH")
	if path == "" {
		path, _ = filepath.Abs("../../.local/vyper-wasm/sea/etherview-solcjs")
	}
	binary, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("built WASM SEA required; run make compiler-install: ", err)
	}
	executor, root := writeTestSolcJSRuntime(t)
	makeRuntimeWritable(t, root)
	if err := os.Chmod(executor, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executor, binary, 0555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(executor, 0555); err != nil {
		t.Fatal(err)
	}
	// The identity-only fixture contains a dummy libatomic. A real Linux SEA
	// loads that SONAME, so give this execution fixture the actual host library.
	if runtime.GOOS == "linux" {
		output, err := exec.CommandContext(t.Context(), "ldd", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		var library string
		for line := range strings.SplitSeq(string(output), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 3 && fields[0] == "libatomic.so.1" && filepath.IsAbs(fields[2]) {
				library = fields[2]
			}
		}
		if library == "" {
			t.Fatal("real Linux Vyper execution fixture requires libatomic")
		}
		data, err := os.ReadFile(library)
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "lib", "libatomic.so.1")
		if err := os.Chmod(target, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, data, 0444); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0444); err != nil {
			t.Fatal(err)
		}
	}
	mutateTestManifest(t, root, func(m *solcJSRuntimeManifest) {
		m.Files[0] = testManifestFile(t, root, executor, "executor", "")
		m.Files[1] = testManifestFile(t, root, filepath.Join(root, "lib", "libatomic.so.1"), "library", "libatomic.so.1")
	})
	makeRuntimeReadOnly(t, root)
	shared := copyWASMTestTree(t, "../../.local/vyper-wasm/shared")
	return &VyperCompiler{Path: executor, SharedPath: shared, Timeout: 10 * time.Second}
}

func newVyperTestCompiler(t *testing.T) *VyperCompiler {
	t.Helper()
	compiler := newVyperTestHost(t)
	compiler.PackagePath = copyWASMTestTree(t, "../../.local/vyper-wasm/packages/0.4.3")
	raw, err := os.ReadFile(filepath.Join(compiler.PackagePath, "package-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	compiler.Version = VyperCompilerVersion
	compiler.CompilerDigest, err = decodeCatalogDigest(VyperCompilerSHA256)
	if err != nil {
		t.Fatal(err)
	}
	compiler.ManifestDigest = sha256.Sum256(raw)
	return compiler
}

func readyVyperTestCompiler(t *testing.T) *VyperCompiler {
	t.Helper()
	compiler := newVyperTestCompiler(t)
	if err := compiler.ValidateRuntime(t.Context()); err != nil {
		args, _ := compiler.wasmArguments([]string{"--self-test"})
		cmd := exec.CommandContext(t.Context(), compiler.Path, args...)
		cmd.Env = []string{}
		out, e := cmd.CombinedOutput()
		t.Fatalf("%v; direct=%v %s; args=%q", err, e, out, args)
	}
	return compiler
}

func TestVyperRuntime(t *testing.T) {
	compiler := readyVyperTestCompiler(t)
	input := `{"language":"Vyper","sources":{"A.vy":{"content":"@external\ndef value() -> uint256:\n    return 42\n"}},"settings":{"search_paths":["."],"optimize":"gas","outputSelection":{"A.vy":["abi","metadata","layout","evm.bytecode.object","evm.deployedBytecode.object","evm.methodIdentifiers","userdoc","devdoc"]}}}`
	first, err := compiler.Compile(context.Background(), LanguageVyper, VyperCompilerVersion, []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	second, err := compiler.Compile(context.Background(), LanguageVyper, VyperCompilerVersion, []byte(input))
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("testdata/compiler/vyper/plain.input.output.json")
	if err != nil || !equalJSONValue(first, fixture) {
		t.Fatalf("real compiler differs from pinned fixture: %v", err)
	}
	if string(first) != string(second) {
		t.Fatal("nondeterministic compiler output")
	}
	provenance, err := compiler.Resolve(context.Background(), LanguageVyper, VyperCompilerVersion)
	if err != nil {
		t.Fatal(err)
	}
	provenance.ExecutorDigest[0] ^= 1
	if _, err = compiler.CompilePinned(context.Background(), LanguageVyper, VyperCompilerVersion, provenance, []byte(input)); err != ErrCompilerProvenanceConflict {
		t.Fatalf("changed provenance: %v", err)
	}
	if _, err = compiler.Compile(context.Background(), LanguageVyper, "0.4.2", []byte(input)); err != ErrCompilerVersionUnavailable {
		t.Fatalf("wrong version: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = compiler.Compile(ctx, LanguageVyper, VyperCompilerVersion, []byte(input)); err == nil {
		t.Fatal("canceled compile succeeded")
	}
}

func TestVyperManifestRejectsUnsafeInputs(t *testing.T) {
	for _, path := range []string{"", "relative/etherview-vyper", filepath.Join(t.TempDir(), "etherview-vyper")} {
		if _, _, err := validateVyperWASMTree(path, "package-manifest.json", [sha256.Size]byte{}); err == nil {
			t.Fatalf("accepted %q", path)
		}
	}
}

func TestVyperUnavailableRuntimeDoesNotRetryCatalog(t *testing.T) {
	compiler := &VyperCompiler{}
	_, err := compiler.Resolve(context.Background(), LanguageVyper, VyperCompilerVersion)
	if err != ErrVyperRuntimeUnavailable || transientCompilerError(err) {
		t.Fatalf("unavailable fixed runtime must terminate the claimed attempt: %v", err)
	}
}

func TestVyperRuntimeTimeoutCleansProcessAndCanCompileAgain(t *testing.T) {
	compiler := newVyperTestCompiler(t)
	compiler.Timeout = vyperMatrixCompileTimeout
	if err := compiler.ValidateRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile("testdata/compiler/vyper/plain.input.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Language string `json:"language"`
		Sources  map[string]struct {
			Content string `json:"content"`
		} `json:"sources"`
		Settings json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(original, &document); err != nil {
		t.Fatal(err)
	}
	source := document.Sources["A.vy"]
	source.Content = strings.Repeat("@external\ndef slow() -> uint256:\n    return 1\n", 20000)
	document.Sources["A.vy"] = source
	large, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []string{"compiler", "caller"} {
		t.Run(limit, func(t *testing.T) {
			compiler.Timeout = vyperMatrixCompileTimeout
			ctx := t.Context()
			if limit == "compiler" {
				compiler.Timeout = 50 * time.Millisecond
			} else {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
			}
			if _, err := compiler.Compile(ctx, LanguageVyper, VyperCompilerVersion, large); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("bounded compile error=%v", err)
			}
			compiler.Timeout = vyperMatrixCompileTimeout
			if _, err := compiler.Compile(t.Context(), LanguageVyper, VyperCompilerVersion, original); err != nil {
				t.Fatalf("compile after process cleanup: %v", err)
			}
		})
	}
}

func TestVyperRuntimeHonorsConfiguredInputLimit(t *testing.T) {
	compiler := readyVyperTestCompiler(t)
	compiler.MaxInputBytes = 16 << 20
	raw, err := json.Marshal(map[string]any{
		"language": "Vyper",
		"sources":  map[string]any{"A.vy": map[string]string{"content": "@external\ndef value() -> uint256:\n    return 42\n#" + strings.Repeat("x", (5<<20)+1024)}},
		"settings": map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	input, err := PrepareVyperStandardJSON(raw, "A.vy", VyperCompilerVersion, compiler.MaxInputBytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(input) <= defaultCompilerInputBytes {
		t.Fatal("fixture must exceed the old hardcoded limit")
	}
	compiler.MaxInputBytes = len(input)
	output, err := compiler.Compile(context.Background(), LanguageVyper, VyperCompilerVersion, input)
	if err != nil {
		t.Fatalf("compile at configured input boundary: %v", err)
	}
	var result struct {
		Contracts map[string]json.RawMessage `json:"contracts"`
	}
	if json.Unmarshal(output, &result) != nil || len(result.Contracts) != 1 {
		t.Fatal("large valid input did not compile")
	}
	compiler.MaxInputBytes--
	if _, err := compiler.Compile(context.Background(), LanguageVyper, VyperCompilerVersion, input); err == nil {
		t.Fatal("input beyond configured boundary was accepted")
	}
	// A configured ceiling is not an allocation request: this exceeds the
	// WASM linear-memory limit but the actual input is tiny.
	compiler.MaxInputBytes = 1 << 30
	small, err := os.ReadFile("testdata/compiler/vyper/plain.input.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compiler.Compile(context.Background(), LanguageVyper, VyperCompilerVersion, small); err != nil {
		t.Fatalf("small input with a large configured ceiling: %v", err)
	}
}

func TestVyperHelperRejectsInvalidLimits(t *testing.T) {
	compiler := newVyperTestCompiler(t)
	input, err := os.ReadFile("testdata/compiler/vyper/plain.input.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--compile"},
		{"--compile", "0", "1024"},
		{"--compile", "-1", "1024"},
		{"--compile", "01", "1024"},
		{"--compile", "1024", "0"},
		{"--compile", "18446744073709551615", "1024"},
		{"--compile", strconv.Itoa(len(input) - 1), strconv.Itoa(defaultCompilerOutputBytes)},
		{"--compile", strconv.Itoa(len(input)), "1"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			arguments, argErr := compiler.wasmArguments(args)
			if argErr != nil {
				return
			}
			command := exec.CommandContext(ctx, compiler.Path, arguments...)
			command.Env = []string{}
			command.Stdin = strings.NewReader(string(input))
			output, err := command.CombinedOutput()
			if err == nil || string(output) != "compiler runtime failed\n" {
				t.Fatalf("invalid/ exceeded limits: error=%v output=%s", err, output)
			}
		})
	}
}

func TestVyperSubprocessUsesPrivateLibraryDirectory(t *testing.T) {
	t.Setenv("LD_LIBRARY_PATH", "/untrusted-parent-libraries")
	t.Setenv("ETHERVIEW_TEST_SECRET", "parent-only")
	executor, root := writeTestSolcJSRuntime(t)
	marker := filepath.Join(t.TempDir(), "environment")
	makeRuntimeWritable(t, root)
	if err := os.Chmod(executor, 0755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n%s' \"$LD_LIBRARY_PATH\" \"${ETHERVIEW_TEST_SECRET-unset}\" > " + shellQuote(marker) + "\nprintf '{}'\n"
	if err := os.WriteFile(executor, []byte(script), 0555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(executor, 0555); err != nil {
		t.Fatal(err)
	}
	mutateTestManifest(t, root, func(manifest *solcJSRuntimeManifest) {
		manifest.Files[0] = testManifestFile(t, root, executor, "executor", "")
	})
	compiler := &VyperCompiler{Path: executor, SharedPath: copyWASMTestTree(t, "../../.local/vyper-wasm/shared")}
	identity, err := compiler.validateHelper()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compiler.runExpected(t.Context(), []string{"--self-test"}, nil, identity); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != filepath.Join(root, "lib")+"\nunset" {
		t.Fatal("Vyper subprocess did not isolate its library path and environment")
	}
}
