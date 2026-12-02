// Command coverage-go unions text coverage profiles without discarding source
// files unique to a build profile or database driver.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var coverageLine = regexp.MustCompile(`^(.+:[0-9]+\.[0-9]+,[0-9]+\.[0-9]+) ([0-9]+) ([0-9]+)$`)

type block struct {
	statements int
	covered    bool
}

func mergeProfiles(paths []string) ([]byte, error) {
	if len(paths) == 0 {
		return nil, errors.New("at least one coverage profile is required")
	}
	blocks := map[string]block{}
	instrumentation := map[string]map[string]int{}
	for _, path := range paths {
		files := map[string]map[string]int{}
		data, err := os.ReadFile(path) // #nosec G304 -- Coverage profiles are explicit operator-supplied build artifacts, never application inputs.
		if err != nil {
			return nil, err
		}
		scanner := bufio.NewScanner(bytes.NewReader(data))
		if !scanner.Scan() {
			return nil, fmt.Errorf("empty coverage profile: %s", path)
		}
		switch scanner.Text() {
		case "mode: set", "mode: count", "mode: atomic":
		default:
			return nil, fmt.Errorf("unsupported coverage mode: %s", path)
		}
		for scanner.Scan() {
			match := coverageLine.FindStringSubmatch(scanner.Text())
			if match == nil {
				return nil, fmt.Errorf("invalid coverage block: %s", path)
			}
			statements, err := strconv.Atoi(match[2])
			if err != nil {
				return nil, err
			}
			hits, err := strconv.ParseUint(match[3], 10, 64)
			if err != nil {
				return nil, err
			}
			prior, exists := blocks[match[1]]
			if exists && prior.statements != statements {
				return nil, fmt.Errorf("inconsistent source instrumentation: %s", match[1])
			}
			blocks[match[1]] = block{statements: statements, covered: prior.covered || hits > 0}
			file, _, _ := strings.Cut(match[1], ":")
			if files[file] == nil {
				files[file] = map[string]int{}
			}
			files[file][match[1]] = statements
		}
		if err := scanner.Err(); err != nil {
			return nil, err
		}
		for file, signature := range files {
			if previous, exists := instrumentation[file]; exists && !maps.Equal(previous, signature) {
				return nil, fmt.Errorf("inconsistent source instrumentation: %s in %s", file, path)
			}
			instrumentation[file] = signature
		}
	}
	names := make([]string, 0, len(blocks))
	for name := range blocks {
		names = append(names, name)
	}
	slices.Sort(names)
	var output bytes.Buffer
	output.WriteString("mode: set\n")
	for _, name := range names {
		b := blocks[name]
		hit := 0
		if b.covered {
			hit = 1
		}
		fmt.Fprintf(&output, "%s %d %d\n", name, b.statements, hit)
	}
	return output.Bytes(), nil
}

func main() {
	output := flag.String("output", "", "merged coverage profile path")
	complete := flag.Bool("require-complete", false, "fail unless every executable statement is covered")
	flag.Parse()
	if *output == "" {
		fmt.Fprintln(os.Stderr, "-output is required")
		os.Exit(1)
	}
	data, err := mergeProfiles(flag.Args())
	if err == nil {
		err = os.MkdirAll(filepath.Dir(*output), 0700)
	}
	if err == nil {
		err = os.WriteFile(*output, data, 0600)
	}
	if err == nil && *complete {
		err = requireComplete(data)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func requireComplete(data []byte) error {
	measured := false
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		match := coverageLine.FindSubmatch(line)
		if match == nil || string(match[2]) == "0" {
			continue
		}
		measured = true
		if string(match[3]) == "0" {
			return fmt.Errorf("coverage is below 100%%: uncovered source block %s", match[1])
		}
	}
	if !measured {
		return errors.New("coverage has no executable source statements")
	}
	return nil
}
