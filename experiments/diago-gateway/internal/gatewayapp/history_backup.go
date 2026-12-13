package gatewayapp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"example.com/usb4g/diago-gateway/internal/atbroker"
	"example.com/usb4g/diago-gateway/internal/config"
	"example.com/usb4g/diago-gateway/internal/smsstore"
)

// importAndBackup continues backup even if the HTTP request goes away after a
// partial import. Only non-content counts and backup metadata enter the report.
func importAndBackup(ctx context.Context, h *atbroker.Hub, db *smsstore.Store, cfg *config.Config) (any, error) {
	result, importErr := h.ImportHistory(ctx, cfg.HistoryProfile, true)
	if result.Job == 0 {
		return nil, importErr
	}
	result.ImportStatus = "complete"
	if importErr != nil {
		result.ImportStatus = "incomplete"
	}
	result.BackupStatus = "backup_failed"
	result.ReportStatus = "report_failed"
	bctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	dir := filepath.Join(filepath.Dir(cfg.DatabasePath), "backups")
	name := fmt.Sprintf("history-%s-job-%d", time.Now().UTC().Format("20060102T150405.000000000Z"), result.Job)
	path := filepath.Join(dir, name+".db")
	safeMount := verifyDatabaseMount(cfg.DatabaseMount, cfg.DatabaseDevice, path) == nil && verifyDatabaseUUID(cfg.DatabaseDevice, cfg.DatabaseUUID) == nil
	if safeMount {
		if sum, err := db.OnlineBackup(bctx, path); err == nil {
			result.BackupStatus = "complete"
			result.BackupPath = path
			result.BackupSHA256 = sum
		}
	}
	// Create the JSON report exclusively, mode 0600; never include SMS/PDU.
	if !safeMount {
		return result, nil
	}
	result.ReportStatus = "complete"
	data, err := json.Marshal(result)
	if err == nil {
		var f *os.File
		f, err = os.OpenFile(filepath.Join(dir, name+".json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err == nil {
			_, err = f.Write(data)
			if err == nil {
				err = f.Sync()
			}
			if ce := f.Close(); err == nil {
				err = ce
			}
		}
	}
	if err != nil {
		result.ReportStatus = "report_failed"
	}
	return result, nil
}
