package main

import (
	"slices"
	"testing"
)

func TestWorkflowJobsReadsOnlyTopLevelJobs(t *testing.T) {
	const yml = "name: CI\non:\n  push:\njobs:\n  lint:\n    runs-on: x\n    steps:\n      - run: a\n  guard: # comment\n    runs-on: y\nenv:\n  other: 1\n"
	if got := workflowJobs([]byte(yml)); !slices.Equal(got, []string{"lint", "guard"}) {
		t.Fatalf("jobs = %v", got)
	}
}
