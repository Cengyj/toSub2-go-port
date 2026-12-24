package inventory

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"tosub2-go-port/internal/privatefile"
)

func TestProjectUploadDeliverySurvivesInterruption(t *testing.T) {
	const target = "sub2api"
	for _, mode := range []string{"before-send", "uncertain-intent", "lost", "failed-receipt", "saved", "rejected", "cancel-after-send"} {
		t.Run(mode, func(t *testing.T) {
			r, protector := setup(t)
			other := New(filepath.Dir(filepath.Dir(r.root)), protector)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			row := account(1)
			marker, err := r.ProjectUploadMarker(ctx, target, instance, row, "")
			if err != nil || marker == "" {
				t.Fatal("unavailable marker", err)
			}
			dir, _, _ := r.projectUploadDir(target, instance)
			assertDelivery := func(want string) {
				t.Helper()
				items, err := other.ProjectUploads(t.Context(), target, instance)
				if err != nil || len(items) != 1 || items[0].Marker != marker || items[0].Delivery != want {
					t.Fatal("incorrect durable delivery", want, err)
				}
			}
			assertDelivery("")
			write := r.writeFile
			projectWrites := 0
			r.writeFile = func(ctx context.Context, path string, b []byte) error {
				if filepath.Dir(path) == dir {
					projectWrites++
					switch {
					case mode == "before-send" && projectWrites == 1, mode == "failed-receipt" && projectWrites == 2:
						return io.ErrClosedPipe
					case mode == "uncertain-intent" && projectWrites == 1:
						if err := write(ctx, path, b); err != nil {
							return err
						}
						return privatefile.ErrDurabilityUncertain
					}
				}
				return write(ctx, path, b)
			}
			finish, err := r.StartProjectUpload(ctx, target, instance, row, "")
			if mode == "before-send" || mode == "uncertain-intent" {
				if err == nil || finish != nil {
					t.Fatal("failed intent allowed sending")
				}
				assertDelivery("")
				if err := other.CheckAutomaticUpload(ctx, row); err != nil {
					t.Fatal("unused intent not released", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertDelivery("pending")
			if err := other.CheckAutomaticLogin(ctx, row); !errors.Is(err, ErrConflict) {
				t.Error("overlapping login not rejected", err)
			}
			outcome, want := LegacyUploadSaved, "saved"
			switch mode {
			case "lost":
				outcome, want = LegacyUploadUnknown, "pending"
			case "failed-receipt":
				want = "pending"
			case "rejected":
				outcome, want = LegacyUploadRejected, ""
			case "cancel-after-send":
				cancel()
			}
			if err := finish(outcome); (err != nil) != (mode == "failed-receipt") {
				t.Fatal("receipt result", err)
			}
			assertDelivery(want)
			if _, err := other.ProjectUploadMarker(t.Context(), target, instance, row, ""); err != nil {
				t.Fatal("project lease leaked", err)
			}
			if err := other.CheckLegacyUpload(t.Context(), row); err != nil {
				t.Fatal("manual recovery unavailable", err)
			}
		})
	}
}
