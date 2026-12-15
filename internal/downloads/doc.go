// Package downloads is the aria2 client and queue worker, including SSE
// snapshots of job state for live UI updates. The app boots without aria2;
// download endpoints return 503 until it is installed.
package downloads
