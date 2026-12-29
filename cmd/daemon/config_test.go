package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveModules(t *testing.T) {
	tests := []struct {
		name        string
		raw         ModuleFlags
		visited     map[string]bool
		want        ModuleFlags
		wantProfile string
		wantEvict   bool
	}{
		{
			name:    "default profile when no module flags set",
			raw:     ModuleFlags{},
			visited: map[string]bool{},
			want: ModuleFlags{
				Subsonic:   true,
				API:        true,
				GDrive:     true,
				LocalDrive: false,
				Telegram:   true,
				Web:        true,
			},
			wantProfile: "default",
			wantEvict:   true,
		},
		{
			name:        "only api",
			raw:         ModuleFlags{API: true},
			visited:     map[string]bool{"api": true},
			want:        ModuleFlags{API: true},
			wantProfile: "custom",
			wantEvict:   false,
		},
		{
			name:        "only local_drive",
			raw:         ModuleFlags{LocalDrive: true},
			visited:     map[string]bool{"local_drive": true},
			want:        ModuleFlags{LocalDrive: true},
			wantProfile: "custom",
			wantEvict:   false,
		},
		{
			name:        "only subsonic",
			raw:         ModuleFlags{Subsonic: true},
			visited:     map[string]bool{"subsonic": true},
			want:        ModuleFlags{Subsonic: true},
			wantProfile: "custom",
			wantEvict:   false,
		},
		{
			name:        "only gdrive",
			raw:         ModuleFlags{GDrive: true},
			visited:     map[string]bool{"gdrive": true},
			want:        ModuleFlags{GDrive: true},
			wantProfile: "custom",
			wantEvict:   true,
		},
		{
			name:        "only telegram",
			raw:         ModuleFlags{Telegram: true},
			visited:     map[string]bool{"telegram": true},
			want:        ModuleFlags{Telegram: true},
			wantProfile: "custom",
			wantEvict:   false,
		},
		{
			name:        "only web",
			raw:         ModuleFlags{Web: true},
			visited:     map[string]bool{"web": true},
			want:        ModuleFlags{Web: true},
			wantProfile: "custom",
			wantEvict:   false,
		},
		{
			name: "hybrid gdrive + local_drive + telegram + web",
			raw: ModuleFlags{
				GDrive:     true,
				LocalDrive: true,
				Telegram:   true,
				Web:        true,
			},
			visited: map[string]bool{
				"gdrive":      true,
				"local_drive": true,
				"telegram":    true,
				"web":         true,
			},
			want: ModuleFlags{
				GDrive:     true,
				LocalDrive: true,
				Telegram:   true,
				Web:        true,
			},
			wantProfile: "custom",
			wantEvict:   false,
		},
		{
			name:        "explicit subsonic=false activates custom profile",
			raw:         ModuleFlags{Subsonic: false},
			visited:     map[string]bool{"subsonic": true},
			want:        ModuleFlags{},
			wantProfile: "custom",
			wantEvict:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, profile := ResolveModules(tc.raw, tc.visited)
			if got != tc.want {
				t.Fatalf("ResolveModules() = %+v, want %+v", got, tc.want)
			}
			if profile != tc.wantProfile {
				t.Fatalf("profile = %q, want %q", profile, tc.wantProfile)
			}
			if got.EvictionEnabled() != tc.wantEvict {
				t.Fatalf("EvictionEnabled() = %v, want %v", got.EvictionEnabled(), tc.wantEvict)
			}
		})
	}
}

func TestRunModules_GracefulShutdown(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	var started, stopped atomic.Int32

	mods := []Module{
		funcModule{
			name: "m1",
			fn: func(ctx context.Context) error {
				started.Add(1)
				<-ctx.Done()
				stopped.Add(1)
				return nil
			},
		},
		funcModule{
			name: "m2",
			fn: func(ctx context.Context) error {
				started.Add(1)
				<-ctx.Done()
				stopped.Add(1)
				return nil
			},
		},
	}

	done := make(chan struct{})
	go func() {
		runModules(ctx, stop, mods)
		close(done)
	}()

	time.Sleep(25 * time.Millisecond)
	stop()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runModules did not shut down in time")
	}
	if started.Load() != 2 || stopped.Load() != 2 {
		t.Fatalf("started=%d stopped=%d, want 2/2", started.Load(), stopped.Load())
	}
}

func TestRunModules_StopsAllOnFatalError(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	var siblingStopped atomic.Bool
	mods := []Module{
		funcModule{
			name: "failing",
			fn: func(ctx context.Context) error {
				return errors.New("boom")
			},
		},
		funcModule{
			name: "sibling",
			fn: func(ctx context.Context) error {
				<-ctx.Done()
				siblingStopped.Store(true)
				return nil
			},
		},
	}

	done := make(chan struct{})
	go func() {
		runModules(ctx, stop, mods)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runModules did not stop sibling on fatal error")
	}
	if !siblingStopped.Load() {
		t.Fatal("expected sibling module to be stopped")
	}
}
