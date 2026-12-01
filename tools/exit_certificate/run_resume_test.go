package exit_certificate

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResumeStepArg(t *testing.T) {
	t.Parallel()

	tests := []struct {
		raw      string
		failed   string // step whose (first) occurrence in the expansion failed
		expected string
	}{
		{raw: "submit-", failed: stepUpload, expected: "upload-"},
		{raw: "upload-", failed: stepUpload, expected: "upload-"},
		{raw: "wait-", failed: stepUpload, expected: "upload-"},
		{raw: "upload", failed: stepUpload, expected: "upload"},
		{raw: "submit,wait,upload", failed: stepUpload, expected: "upload"},
		{raw: "submit, wait , upload", failed: stepUpload, expected: "upload"},
		{raw: "sign-upload", failed: stepUpload, expected: "upload"},
		{raw: "submit-upload", failed: stepUpload, expected: "upload"},
		{raw: "upload-upload", failed: stepUpload, expected: "upload"},
		// Steps listed after the failed one are kept (upload may not stay the last step).
		{raw: "submit-upload,pending_claims", failed: stepUpload, expected: "upload,pending_claims"},
		{raw: "submit,upload,pending_claims", failed: stepUpload, expected: "upload,pending_claims"},
		// A range keeps its explicit end past the failed step.
		{raw: "a-c", failed: "b2", expected: "b2-c"},
		{raw: "a-b", failed: "b2", expected: "b2-b"},
		{raw: "a-b", failed: "b3", expected: "b3"},
	}
	for _, tc := range tests {
		t.Run(tc.raw+"/"+tc.failed, func(t *testing.T) {
			t.Parallel()

			steps, err := parseStepList(tc.raw)
			require.NoError(t, err)
			idx := -1
			for i, s := range steps {
				if s == tc.failed {
					idx = i
					break
				}
			}
			require.GreaterOrEqual(t, idx, 0)

			got, err := resumeStepArg(tc.raw, idx)
			require.NoError(t, err)
			require.Equal(t, tc.expected, got)

			// The resumed list is exactly the tail of the original expansion.
			resumed, err := parseStepList(got)
			require.NoError(t, err)
			require.Equal(t, steps[idx:], resumed)
		})
	}
}

func TestResumeStepArgOutOfRange(t *testing.T) {
	t.Parallel()

	_, err := resumeStepArg("submit,wait", 2)
	require.ErrorContains(t, err, "out of range")
}

func TestWithStepArg(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		args     []string
		expected []string
	}{
		{
			name:     "separate value",
			args:     []string{"exit_certificate", "--config", "c.toml", "--step", "submit-", "--verbose"},
			expected: []string{"exit_certificate", "--config", "c.toml", "--step", "upload-", "--verbose"},
		},
		{
			name:     "equals form",
			args:     []string{"exit_certificate", "--step=submit-", "-c", "c.toml"},
			expected: []string{"exit_certificate", "--step=upload-", "-c", "c.toml"},
		},
		{
			name:     "single dash",
			args:     []string{"exit_certificate", "-step", "submit-"},
			expected: []string{"exit_certificate", "-step", "upload-"},
		},
		{
			name:     "single dash equals",
			args:     []string{"exit_certificate", "-step=submit-"},
			expected: []string{"exit_certificate", "-step=upload-"},
		},
		{
			name:     "absent",
			args:     []string{"exit_certificate", "-c", "c.toml"},
			expected: []string{"exit_certificate", "-c", "c.toml", "--step", "upload-"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			orig := append([]string(nil), tc.args...)
			require.Equal(t, tc.expected, withStepArg(tc.args, "upload-"))
			require.Equal(t, orig, tc.args, "the input slice must not be modified")
		})
	}
}

func TestRunStepListUploadFailureReturnsError(t *testing.T) {
	t.Parallel()

	cfg := &Config{Options: Options{OutputDir: t.TempDir()}} // no archiveURI: upload fails
	err := runStepList(context.Background(), cfg, "upload-", []string{stepUpload})
	require.ErrorContains(t, err, "requires options.archiveURI")
}
