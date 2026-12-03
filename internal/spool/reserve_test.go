package spool_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/PublicAI01/trajector-cli/internal/spool"
)

func TestRecordsStopAtAQuarterShortOfTheQuotaAndRawcallsFillTheRest(t *testing.T) {
	dir := t.TempDir()
	s, err := spool.Create(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteSegment(segment(sessionA, "hash-a", 0, noon)); err != nil {
		t.Fatal(err)
	}
	per := s.Usage()
	quota := 40 * per
	s.SetQuota(quota)
	limit := quota - quota/4

	stored := 1
	for index := 1; ; index++ {
		err := s.WriteSegment(segment(sessionA, "hash-a", index, noon))
		if errors.Is(err, spool.ErrQuotaExceeded) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		stored++
	}
	if usage := s.Usage(); usage > limit || usage <= limit-2*per {
		t.Fatalf("records stopped at %d bytes after %d segments, want just under %d of a %d quota", usage, stored, limit, quota)
	}
	if err := s.Writable(); err != nil {
		t.Errorf("Writable with only the reserve left = %v, want rawcalls still accepted", err)
	}

	rawcalls := 0
	for ; ; rawcalls++ {
		err := s.Write(storedRawcall(t, fmt.Sprintf("msg_%04d", rawcalls), "", "hash-a", noon))
		if errors.Is(err, spool.ErrQuotaExceeded) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if usage := s.Usage(); rawcalls == 0 || usage <= limit || usage > quota {
		t.Errorf("rawcalls stored %d, usage %d, want rawcalls to fill the reserve up to the %d quota", rawcalls, usage, quota)
	}
}

func TestEveryRecordWriteIsRefusedInTheReserveAndLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	s, err := spool.Create(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	probe, err := spool.Create(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := probe.Write(storedRawcall(t, "msg_00", "", "hash-a", noon)); err != nil {
		t.Fatal(err)
	}
	for index := 0; s.Usage() < 3*probe.Usage(); index++ {
		if err := s.WriteSegment(segment(sessionA, "hash-a", 100+index, noon)); err != nil {
			t.Fatal(err)
		}
	}
	quota := s.Usage()
	for quota-quota/4 < s.Usage() {
		quota++
	}
	s.SetQuota(quota)

	held := segment(sessionB, "hash-a", 0, noon)
	holdSegment(t, s, held)
	refused := segment(sessionA, "hash-a", 1, noon)
	refusedSnap := snapshot(t, sessionA, "hash-a", `{"agentId":"0001"}`, noon)
	refusedGit := gitSnapshotForHashA(sessionA, "1111111111111111111111111111111111111111", noon)
	day := filepath.Join(dir, recordsDir, "20260801")
	tests := []struct {
		name  string
		write func() error
		path  string
	}{
		{"segment", func() error { return s.WriteSegment(refused) }, filepath.Join(day, refused.RecordID+".json")},
		{"snapshot", func() error { return s.WriteMetaSnapshot(refusedSnap) }, filepath.Join(day, refusedSnap.RecordID+".json")},
		{"git snapshot", func() error { return s.WriteGitSnapshot(refusedGit) }, filepath.Join(day, refusedGit.RecordID+".json")},
		{"release", func() error { return s.Release(held.RecordID) }, filepath.Join(day, held.RecordID+".json")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.write(); !errors.Is(err, spool.ErrQuotaExceeded) {
				t.Fatalf("write into the reserve = %v, want ErrQuotaExceeded", err)
			}
			if fileExists(t, tc.path) {
				t.Error("refused write left a file in the records slot")
			}
		})
	}
	if !fileExists(t, filepath.Join(dir, heldDir, "20260801", held.RecordID+".json")) {
		t.Error("a refused release took the record out of the held slot")
	}
	if err := s.Writable(); err != nil {
		t.Errorf("Writable = %v, want rawcalls still accepted", err)
	}
	if err := s.Write(storedRawcall(t, "msg_01", "", "hash-a", noon)); err != nil {
		t.Errorf("rawcall into the reserve = %v, want it stored", err)
	}
}
