package downloads

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCancelJobDeletesPartialAndAria2Sidecar(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, Options{})
	ctx := context.Background()
	title, ep := env.seedTitleEpisode(t, "Cancel Show", "available")
	job, err := env.worker.CreateJob(ctx, title, ep)
	if err != nil {
		t.Fatal(err)
	}
	if job.DestPath == "" {
		t.Fatal("job has no dest path")
	}
	if err := os.MkdirAll(filepath.Dir(job.DestPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(job.DestPath, []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(job.DestPath+".aria2", []byte("state"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := env.worker.CancelJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Cancelled jobs persist as status "error" with a cancelled note.
	if out.Status != "error" {
		t.Errorf("status = %q, want error (cancelled)", out.Status)
	}
	for _, p := range []string{job.DestPath, job.DestPath + ".aria2"} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s still present after cancel (err %v)", p, err)
		}
	}
}
