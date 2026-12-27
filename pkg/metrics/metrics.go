package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	serverLabels = []string{
		"server_type", // Backend type: plex
		"server",      // Server friendly name
		"server_id",   // Server unique id
	}

	libraryLabels = append(append([]string(nil), serverLabels...),
		"library_type", // movie, show, or artist ?
		"library",      // Library friendly name
		"library_id",   // Library unique id
	)

	playLabels = append(append([]string(nil), libraryLabels...),
		"media_type",             // Movies, tv_shows, music, or live_tv
		"title",                  // For tv shows this is the series title. For music this is the artist.
		"child_title",            // For tv shows this is the season title. For music this is the album title.
		"grandchild_title",       // For tv shows this is the episode title. For music this is the track title.
		"stream_type",            // DirectPlay, DirectStream, or transcode
		"stream_resolution",      // Destination resolution
		"stream_file_resolution", // Source resolution
		"stream_bitrate",         //
		"device",                 // Device friendly name
		"device_type",            //
		"location",               // lan or wan
		"user",                   // User name
		"session",
	)

	PlexUp = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "plex_up",
		Help: "1 if the last refresh of server state from Plex succeeded, 0 otherwise",
	})

	ServerInfo = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "server_info",
	}, append(append([]string(nil), serverLabels...), "version", "platform", "platform_version"))

	ServerHostCpuUtilization = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "host_cpu_util",
	}, serverLabels)

	ServerHostMemUtilization = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "host_mem_util",
	}, serverLabels)

	MetricsLibraryDurationTotalDesc = prometheus.NewDesc(
		"library_duration_total",
		"Total duration of a library in ms",
		libraryLabels,
		nil,
	)

	MetricsLibraryStorageTotalDesc = prometheus.NewDesc(
		"library_storage_total",
		"Total storage size of a library in Bytes",
		libraryLabels,
		nil,
	)

	MetricPlayCountDesc = prometheus.NewDesc(
		"plays_total",
		"Total play counts",
		playLabels,
		nil,
	)

	MetricPlaySecondsTotalDesc = prometheus.NewDesc(
		"play_seconds_total",
		"Total play time per session",
		playLabels,
		nil,
	)

	MetricBufferEventsTotalDesc = prometheus.NewDesc(
		"buffer_events_total",
		"Times a session entered the buffering state",
		playLabels,
		nil,
	)

	MetricBufferingSecondsTotalDesc = prometheus.NewDesc(
		"buffering_seconds_total",
		"Total time a session spent buffering",
		playLabels,
		nil,
	)

	MetricSessionBandwidthDesc = prometheus.NewDesc(
		"session_bandwidth_kbps",
		"Bandwidth Plex reports for a session's playback in kbps",
		playLabels,
		nil,
	)

	MetricTranscodeSpeedDesc = prometheus.NewDesc(
		"transcode_speed",
		"Speed of a session's transcode, where 1.0 is real time",
		playLabels,
		nil,
	)

	MetricTranscodeThrottledDesc = prometheus.NewDesc(
		"transcode_throttled",
		"1 if Plex has throttled a session's transcode because it is far enough ahead of playback",
		playLabels,
		nil,
	)

	MetricTranscodeLeadDesc = prometheus.NewDesc(
		"transcode_lead_seconds",
		"Seconds of media a session's transcode has ready past the position the player last reported",
		playLabels,
		nil,
	)

	MetricEstimatedTransmittedBytesTotal = prometheus.NewDesc(
		"estimated_transmit_bytes_total",
		"Total estimated bytes transmitted",
		serverLabels, nil)

	MetricTransmittedBytesTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "transmit_bytes_total",
	}, serverLabels)
)

func Register(collectors ...prometheus.Collector) {
	prometheus.MustRegister(collectors...)
}

func LibraryDuration(value int64,
	serverType, serverName, serverID,
	libraryType, libraryName, libraryID string,
) prometheus.Metric {

	return prometheus.MustNewConstMetric(MetricsLibraryDurationTotalDesc,
		prometheus.GaugeValue,
		float64(value),
		serverType, serverName, serverID,
		libraryType, libraryName, libraryID,
	)
}

func LibraryStorage(value int64,
	serverType, serverName, serverID,
	libraryType, libraryName, libraryID string,
) prometheus.Metric {

	return prometheus.MustNewConstMetric(MetricsLibraryStorageTotalDesc,
		prometheus.GaugeValue,
		float64(value),
		serverType, serverName, serverID,
		libraryType, libraryName, libraryID,
	)
}
