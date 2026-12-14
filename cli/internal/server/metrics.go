package server

import "sync/atomic"

// ServerMetrics tracks race-free atomic operational counters for Cloud Run observability.
type ServerMetrics struct {
	BlobUploads          atomic.Int64
	BlobHits             atomic.Int64
	BlobMisses           atomic.Int64
	BlobBytesUploaded    atomic.Int64
	BlobBytesDownloaded  atomic.Int64
	CasMissingQueries    atomic.Int64
	CasMissingHits       atomic.Int64
	CasMissingMisses     atomic.Int64
	CasBatchPuts         atomic.Int64
	CasBatchGets         atomic.Int64
	CacheUploads         atomic.Int64
	CacheHits            atomic.Int64
	CacheMisses          atomic.Int64
	CacheBytesUploaded   atomic.Int64
	CacheBytesDownloaded atomic.Int64
	CheckpointPublishes  atomic.Int64
	CheckpointReads      atomic.Int64
	BindingWrites        atomic.Int64
	BindingReads         atomic.Int64
	AuthFailures         atomic.Int64
	OIDCAuthSuccesses    atomic.Int64
	DirectRedirects      atomic.Int64
	DirectUploadURLs     atomic.Int64
}

// MetricsSnapshot is the JSON payload returned by GET /v1/metrics.
type MetricsSnapshot struct {
	BlobUploads          int64 `json:"blobUploads"`
	BlobHits             int64 `json:"blobHits"`
	BlobMisses           int64 `json:"blobMisses"`
	BlobBytesUploaded    int64 `json:"blobBytesUploaded"`
	BlobBytesDownloaded  int64 `json:"blobBytesDownloaded"`
	CasMissingQueries    int64 `json:"casMissingQueries"`
	CasMissingHits       int64 `json:"casMissingHits"`
	CasMissingMisses     int64 `json:"casMissingMisses"`
	CasBatchPuts         int64 `json:"casBatchPuts"`
	CasBatchGets         int64 `json:"casBatchGets"`
	CacheUploads         int64 `json:"cacheUploads"`
	CacheHits            int64 `json:"cacheHits"`
	CacheMisses          int64 `json:"cacheMisses"`
	CacheBytesUploaded   int64 `json:"cacheBytesUploaded"`
	CacheBytesDownloaded int64 `json:"cacheBytesDownloaded"`
	CheckpointPublishes  int64 `json:"checkpointPublishes"`
	CheckpointReads      int64 `json:"checkpointReads"`
	BindingWrites        int64 `json:"bindingWrites"`
	BindingReads         int64 `json:"bindingReads"`
	AuthFailures         int64 `json:"authFailures"`
	OIDCAuthSuccesses    int64 `json:"oidcAuthSuccesses"`
	DirectRedirects      int64 `json:"directRedirects"`
	DirectUploadURLs     int64 `json:"directUploadUrls"`
}

func (m *ServerMetrics) Snapshot() MetricsSnapshot {
	return MetricsSnapshot{
		BlobUploads:          m.BlobUploads.Load(),
		BlobHits:             m.BlobHits.Load(),
		BlobMisses:           m.BlobMisses.Load(),
		BlobBytesUploaded:    m.BlobBytesUploaded.Load(),
		BlobBytesDownloaded:  m.BlobBytesDownloaded.Load(),
		CasMissingQueries:    m.CasMissingQueries.Load(),
		CasMissingHits:       m.CasMissingHits.Load(),
		CasMissingMisses:     m.CasMissingMisses.Load(),
		CasBatchPuts:         m.CasBatchPuts.Load(),
		CasBatchGets:         m.CasBatchGets.Load(),
		CacheUploads:         m.CacheUploads.Load(),
		CacheHits:            m.CacheHits.Load(),
		CacheMisses:          m.CacheMisses.Load(),
		CacheBytesUploaded:   m.CacheBytesUploaded.Load(),
		CacheBytesDownloaded: m.CacheBytesDownloaded.Load(),
		CheckpointPublishes:  m.CheckpointPublishes.Load(),
		CheckpointReads:      m.CheckpointReads.Load(),
		BindingWrites:        m.BindingWrites.Load(),
		BindingReads:         m.BindingReads.Load(),
		AuthFailures:         m.AuthFailures.Load(),
		OIDCAuthSuccesses:    m.OIDCAuthSuccesses.Load(),
		DirectRedirects:      m.DirectRedirects.Load(),
		DirectUploadURLs:     m.DirectUploadURLs.Load(),
	}
}
