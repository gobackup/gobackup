package storage

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/gobackup/gobackup/logger"
)

// pendingState holds the packages that could not be saved to the remote state yet.
type pendingState struct {
	fileName string
	packages PackageList
}

// localFileFor returns the local state file for the remote state at stateURL.
// Configs with the same model and storage name but another bucket or path must not
// share one: packages of the other place would count for `keep`.
func localFileFor(cyclerFileName, stateURL string) string {
	// The query is a signature that changes on every run
	location, _, _ := strings.Cut(stateURL, "?")
	hash := sha256.Sum256([]byte(location))
	return fmt.Sprintf("%s.%x.json", strings.TrimSuffix(cyclerFileName, ".json"), hash[:8])
}

// hasLocalFile reports whether there is a file from localFileFor for any place.
func hasLocalFile(cyclerFileName string) bool {
	name := strings.TrimSuffix(filepath.Base(cyclerFileName), ".json")
	pattern := regexp.MustCompile("^" + regexp.QuoteMeta(name) + `\.[0-9a-f]{16}\.json$`)
	files, _ := os.ReadDir(filepath.Dir(cyclerFileName))
	return slices.ContainsFunc(files, func(file os.DirEntry) bool { return pattern.MatchString(file.Name()) })
}

// loadPending reads the pending packages that belong to a local state file.
func loadPending(localFile string) *pendingState {
	p := &pendingState{fileName: strings.TrimSuffix(localFile, ".json") + ".pending.json"}
	p.addFromFile(p.fileName)
	return p
}

// addFromFile adds the packages listed in a file, if it exists.
func (p *pendingState) addFromFile(fileName string) {
	data, err := os.ReadFile(fileName)
	if os.IsNotExist(err) {
		return
	}
	var packages PackageList
	if err == nil {
		err = json.Unmarshal(data, &packages)
	}
	if err != nil {
		logger.Tag("Cycler").Warnf("Failed to load pending cycler state: %v", err)
	}
	p.packages = append(p.packages, packages...)
}

// mergeInto returns packages with the pending ones added, oldest first.
func (p *pendingState) mergeInto(packages PackageList) PackageList {
	if len(p.packages) == 0 {
		return packages
	}

	for _, pkg := range p.packages {
		// It is already there if an upload of the state succeeded but was reported as failed
		if !slices.ContainsFunc(packages, func(other Package) bool {
			return other.FileKey == pkg.FileKey && other.CreatedAt.Equal(pkg.CreatedAt)
		}) {
			packages = append(packages, pkg)
		}
	}
	slices.SortStableFunc(packages, func(a, b Package) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return packages
}

// addAndSave keeps pkg for the next run that can save the remote state.
func (p *pendingState) addAndSave(pkg Package) {
	p.packages = append(p.packages, pkg)
	data, err := json.Marshal(p.packages)
	if err == nil {
		err = os.WriteFile(p.fileName, data, 0660)
	}
	if err != nil {
		logger.Tag("Cycler").Errorf("Failed to save pending cycler state: %v", err)
	}
}

func (p *pendingState) remove() {
	if err := os.Remove(p.fileName); err != nil && !os.IsNotExist(err) {
		logger.Tag("Cycler").Warnf("Failed to remove pending cycler state: %v", err)
	}
}
