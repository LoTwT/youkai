package scan_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/LoTwT/youkai/internal/scan"
)

func TestAdmissionPipelineDrainsInOrder(t *testing.T) {
	for _, mode := range []string{"complete", "cancel", "storage-failure", "drain-failure"} {
		t.Run(mode, func(t *testing.T) {
			admitted := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			releasePersistence := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(releasePersistence)
			second := make(chan struct{})
			var secondOnce sync.Once
			releaseSecond := func() { secondOnce.Do(func() { close(second) }) }
			t.Cleanup(releaseSecond)
			var persisted, recognized []scan.Seq
			var earlyOutcomeErr error
			ctrl := &scriptedController{collect: func(ctx context.Context, h *scan.ControllerHandle) error {
				if err := admitN(3)(ctx, h); err != nil {
					return err
				}
				close(admitted)
				if mode == "cancel" || mode == "storage-failure" {
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			}}
			sink := &recordSink{}
			s, err := scan.Start(scan.Config{
				ID:         scan.ID(mode),
				Capacity:   3,
				Controller: ctrl,
				Deliverer:  sink,
				PersistAdmission: func(seq scan.Seq, observation any) error {
					<-release
					if mode == "complete" && seq == 2 {
						<-second
					}
					persisted = append(persisted, seq)
					if (mode == "storage-failure" || mode == "drain-failure") && seq == 1 {
						return errors.New("disk full")
					}
					return nil
				},
				Recognizer: &scriptedRecognizer{recognize: func(_ context.Context, task scan.Task, submit scan.Submit) error {
					recognized = append(recognized, task.Seq)
					if mode == "complete" && task.Seq == 1 {
						earlyOutcomeErr = submit(task.SessionID, 2, scan.Recognition{Result: "early"})
						releaseSecond()
					}
					return submit(task.SessionID, task.Seq, scan.Recognition{Result: "done"})
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Cancel)
			select {
			case <-admitted:
			case <-time.After(30 * time.Second):
				t.Fatal("collection blocked on persistence before filling capacity")
			}
			if mode == "cancel" {
				s.Cancel()
			}
			if mode == "drain-failure" {
				waitPhase(t, s, scan.PhaseFinalizing)
			}
			releasePersistence()
			snap := waitEnded(t, s)
			want := []scan.Seq{1, 2, 3}
			if !reflect.DeepEqual(persisted, want) {
				t.Fatalf("persistence order %v, want %v", persisted, want)
			}
			switch mode {
			case "complete":
				if earlyOutcomeErr == nil {
					t.Fatal("accepted a result for a task still queued for persistence")
				}
				if snap.End != scan.EndCompleted || !reflect.DeepEqual(recognized, want) {
					t.Fatalf("end %s, recognized %v", snap.End, recognized)
				}
			case "cancel":
				if snap.End != scan.EndCancelled || len(recognized) != 0 {
					t.Fatalf("end %s, recognized %v", snap.End, recognized)
				}
			case "storage-failure", "drain-failure":
				phase := scan.PhaseCapturing
				if mode == "drain-failure" {
					phase = scan.PhaseFinalizing
				}
				assertTrigger(t, snap, scan.TriggerFault, scan.CodeStorageFailure, phase)
				if len(recognized) != 0 {
					t.Fatalf("recognized after persistence failure: %v", recognized)
				}
			}
			reconcile(t, s, sink)
		})
	}
}
