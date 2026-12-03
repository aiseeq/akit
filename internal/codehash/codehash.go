// Package codehash computes hashes for Go package source dependencies.
package codehash

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// fileKinds are the go list fields with the files of a package. IgnoredGoFiles and EmbedFiles are included because
// build-tagged source and embedded data can affect builds.
var fileKinds = []string{"GoFiles", "CgoFiles", "IgnoredGoFiles", "EmbedFiles", "CFiles", "HFiles", "SFiles", "SysoFiles"}

const moduleFields = `{{.ImportPath}}\t{{.Module.Path}}\t{{.Module.Version}}\t{{.Module.Dir}}\t` +
	`{{with .Module.Replace}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{else}}\t\t{{end}}\t{{.Dir}}`

const moduleFieldCount = 8

func listFormat() string {
	var b strings.Builder
	b.WriteString("{{if .Module}}" + strings.ReplaceAll(moduleFields, `\t`, "\t"))
	for _, kind := range fileKinds {
		b.WriteString("\t{{join ." + kind + " \",\"}}")
	}
	b.WriteString("{{end}}")
	return b.String()
}

// unhashedFlags replace files the hash reads: with one of them in GOFLAGS the build uses others.
var unhashedFlags = []string{"-overlay", "-modfile", "-toolexec"}

type moduleFile struct {
	Go        string
	Toolchain string
	Godebug   []struct {
		Key   string
		Value string
	}
	Replace []struct {
		Old struct {
			Path    string
			Version string
		}
		New struct {
			Path    string
			Version string
		}
	}
}

// Hash returns a hash of the package's non-test source dependencies, dependency
// module versions, local replacement files, and build-affecting go.mod directives.
func Hash(packageDir string) (string, error) {
	packageDir, err := filepath.Abs(packageDir)
	if err != nil {
		return "", fmt.Errorf("absolute package path: %w", err)
	}
	goEnv := exec.Command("go", "env", "GOMOD", "GOFLAGS")
	goEnv.Dir = packageDir
	env, err := goEnv.Output()
	if err != nil {
		return "", commandError("go env GOMOD GOFLAGS", err)
	}
	gomod, goflags, _ := strings.Cut(string(env), "\n")
	for _, flag := range unhashedFlags {
		if strings.Contains(goflags, flag) {
			return "", fmt.Errorf("GOFLAGS has %s: the build would use files the hash does not cover", flag)
		}
	}
	cmd := exec.Command("go", "list", "-deps", "-f", listFormat(), ".")
	cmd.Dir = packageDir
	out, err := cmd.Output()
	if err != nil {
		return "", commandError("go list -deps", err)
	}
	modEdit := exec.Command("go", "mod", "edit", "-json", gomod)
	modEdit.Dir = packageDir
	modJSON, err := modEdit.Output()
	if err != nil {
		return "", commandError("go mod edit -json", err)
	}
	var mod moduleFile
	if err := json.Unmarshal(modJSON, &mod); err != nil {
		return "", fmt.Errorf("parse go.mod: %w", err)
	}
	hash := sha256.New()
	if err := writeHash(hash, "go %s\ntoolchain %s\n", mod.Go, mod.Toolchain); err != nil {
		return "", err
	}
	for _, gd := range mod.Godebug {
		if err := writeHash(hash, "godebug %s=%s\n", gd.Key, gd.Value); err != nil {
			return "", err
		}
	}
	for _, r := range mod.Replace {
		if err := writeHash(hash, "replace %s@%s => %s@%s\n", r.Old.Path, r.Old.Version, r.New.Path, r.New.Version); err != nil {
			return "", err
		}
	}
	if err := hashPackages(hash, out); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func commandError(name string, err error) error {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && len(exitErr.Stderr) != 0 {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(exitErr.Stderr)))
	}
	return fmt.Errorf("%s: %w", name, err)
}

func writeHash(w io.Writer, format string, args ...any) error {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return fmt.Errorf("write code hash: %w", err)
	}
	return nil
}

func hashPackages(hash io.Writer, out []byte) error {
	for line := range strings.SplitSeq(strings.TrimRight(string(out), "\n"), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != moduleFieldCount+len(fileKinds) {
			return fmt.Errorf("unexpected go list line %q", line)
		}
		importPath, modPath, version, root := fields[0], fields[1], fields[2], fields[3]
		replacement, replacementVersion, replacementDir, dir := fields[4], fields[5], fields[6], fields[7]
		files := fields[moduleFieldCount:]
		if replacement != "" && replacementVersion != "" || replacement == "" && version != "" {
			// The version fixes the contents; build tags still choose the files.
			if err := writeHash(hash, "module %s@%s => %s@%s %s %q\n", modPath, version, replacement, replacementVersion, importPath, files); err != nil {
				return err
			}
			continue
		}
		if replacement != "" {
			root = replacementDir
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return fmt.Errorf("relative package path: %w", err)
		}
		for i, names := range files {
			if err := hashPackageFiles(hash, fileKinds[i], names, modPath, rel, dir); err != nil {
				return err
			}
		}
	}
	return nil
}

// hashPackageFiles hashes the files with their kind: a build tag moves a file between kinds without changing it.
func hashPackageFiles(hash io.Writer, kind, files, modPath, rel, dir string) error {
	for name := range strings.SplitSeq(files, ",") {
		if name == "" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("read %s: %w", filepath.Join(dir, name), err)
		}
		if err := writeHash(hash, "%s %s/%s %d\n", kind, modPath, filepath.ToSlash(filepath.Join(rel, name)), len(data)); err != nil {
			return err
		}
		if _, err := hash.Write(data); err != nil {
			return fmt.Errorf("hash %s: %w", filepath.Join(dir, name), err)
		}
	}
	return nil
}
