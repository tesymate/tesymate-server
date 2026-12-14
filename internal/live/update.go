package live

// The Tesla API keeps reporting software_update.download_perc/install_perc after an update is
// done (install_perc typically stays at 1), and TeslaMate republishes those values as retained
// MQTT topics. On their own they do not mean an update is running, so the hub only exposes them
// while an update is actually pending or installing.

const (
	keyDownloadPercent = "update_download_percent"
	keyInstallPercent  = "update_install_percent"
)

// updateKeys are the fields that decide whether the update progress fields are meaningful.
var updateKeys = map[string]bool{
	"update_available": true, "state": true, keyDownloadPercent: true, keyInstallPercent: true,
}

// updateActive reports whether an update is pending (update_available) or being installed
// (TeslaMate's "updating" car state).
func updateActive(fields map[string]any) bool {
	return fields["update_available"] == true || fields["state"] == "updating"
}

// effectiveUpdateProgress writes the progress fields as clients should see them into out:
// the raw values while an update is active, nil otherwise. Fields never received stay absent.
func effectiveUpdateProgress(fields, out map[string]any) {
	active := updateActive(fields)
	for _, k := range []string{keyDownloadPercent, keyInstallPercent} {
		v, ok := fields[k]
		if !ok {
			continue
		}
		if !active {
			v = nil
		}
		out[k] = v
	}
}
