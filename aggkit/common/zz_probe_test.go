package common

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProbeFails(t *testing.T) {
	require.Fail(t, "temporary failing test")
}
