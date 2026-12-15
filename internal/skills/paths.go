package skills

import (
	"path/filepath"

	"github.com/undeadindustries/sagittarius/internal/config"
)

// UserSkillsDir returns ~/.sagittarius/skills.
func UserSkillsDir() (string, error) {
	dir, err := config.ResolveSagittariusDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "skills"), nil
}

// UserAgentSkillsDir returns ~/.agents/skills.
func UserAgentSkillsDir() (string, error) {
	home, err := config.ResolveHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".agents", "skills"), nil
}

// ProjectSkillsDir returns <workDir>/.sagittarius/skills.
func ProjectSkillsDir(workDir string) string {
	return ProjectSkillsDirFor(workDir, config.SagittariusDir)
}

// ProjectSkillsDirFor returns <workDir>/<projectDir>/skills, defaulting a
// blank projectDir to config.SagittariusDir (".sagittarius").
func ProjectSkillsDirFor(workDir, projectDir string) string {
	return filepath.Join(config.ProjectSagittariusDirFor(workDir, projectDir), "skills")
}

// ProjectAgentSkillsDir returns <workDir>/.agents/skills.
func ProjectAgentSkillsDir(workDir string) string {
	return filepath.Join(workDir, ".agents", "skills")
}

// DirExists reports whether path is an existing local directory.
func DirExists(path string) bool {
	return DirExistsWithFS(path, osFS{})
}

// DirExistsWithFS reports whether path is an existing directory in fsys.
func DirExistsWithFS(path string, fsys FS) bool {
	if fsys == nil {
		fsys = osFS{}
	}
	info, err := fsys.Stat(path)
	return err == nil && info.IsDir()
}
