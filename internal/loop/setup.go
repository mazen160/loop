package loop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const defaultConfig = `# Loop settings. Uncomment a line to change its default.

# timezone: America/Vancouver    # cron timezone; default: this machine's timezone
# history-retention: 90 days     # how long run summaries are kept
# output-retention: 1 day        # how long stdout and stderr are kept

# Variables for every job. A job's own env entries take precedence.
# env:
#   PATH: /opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin
`

func exampleJob() string {
	return `# Example job. Try it with: loop once list-home
# It runs on its schedule only after: loop schedule enable list-home
id: list-home
name: List home directory
description: Capture a detailed listing of the home directory.
run: ` + exampleHomeCommand() + `
every: 30 mins
`
}

// ensureSetup creates ~/.loop with a commented config.yaml and an example job
// the first time Loop runs. Only the process that creates ~/.loop writes the
// starter files, so concurrent first runs and a later deleted example are safe.
func (a application) ensureSetup() error {
	if err := os.Mkdir(a.root, 0o700); errors.Is(err, os.ErrExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("cannot create Loop's folder: %w", err)
	}
	for _, dir := range []string{"loops", "logs", "state"} {
		if err := os.Mkdir(filepath.Join(a.root, dir), 0o700); err != nil {
			return err
		}
	}
	for name, body := range map[string]string{
		"config.yaml":                            defaultConfig,
		filepath.Join("loops", "list-home.yaml"): exampleJob(),
	} {
		f, err := os.OpenFile(filepath.Join(a.root, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(body)
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	fmt.Fprintf(a.stderr, "Created %s with an example job. Try: loop once list-home\n", a.root)
	return nil
}
