package api

import "testing"

func TestProbeFails(t *testing.T) { t.Fatal("deliberate failure to probe ci-gate") }
