package storage

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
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

// loadPending reads the pending packages that belong to a local state file.
func loadPending(localFile string) *pendingState {
	p := &pendingState{fileName: strings.TrimSuffix(localFile, ".json") + ".pending.json"}

	data, err := os.ReadFile(p.fileName)
	if os.IsNotExist(err) {
		return p
	}
	if err == nil {
		err = json.Unmarshal(data, &p.packages)
	}
	if err != nil {
		logger.Tag("Cycler").Warnf("Failed to load pending cycler state: %v", err)
	}
	return p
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
