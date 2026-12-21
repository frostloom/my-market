package mysqlbackup_test

import (
	"os"
	"strings"
	"testing"
)

func read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestBackupComponentSchedulesDumpWithSecretCredentialsAndRetention(t *testing.T) {
	component := read(t, "kustomization.yaml")
	for _, want := range []string{"cronjob.yaml", "pvc.yaml", "networkpolicy.yaml", "serviceaccount.yaml"} {
		if !strings.Contains(component, want) {
			t.Errorf("component missing resource %q", want)
		}
	}
	cron := read(t, "cronjob.yaml")
	for _, want := range []string{
		"kind: CronJob",
		"schedule: \"0 2 * * *\"",
		"concurrencyPolicy: Forbid",
		"claimName: mysql-backup",
		"mysqldump",
		"--single-transaction",
		"--databases $MYSQL_DATABASES",
		"find /backup",
		"MYSQL_PWD",
		"name: mysql-backup",
		"key: host",
		"key: username",
		"key: password",
		"readOnlyRootFilesystem: true",
		"mountPath: /tmp",
	} {
		if !strings.Contains(cron, want) {
			t.Errorf("backup CronJob missing %q", want)
		}
	}
	if strings.Contains(cron, "CHANGEME") || strings.Contains(cron, "password:") && strings.Contains(cron, "value: ") && strings.Contains(cron, "MYSQL_PASSWORD") {
		t.Error("backup CronJob must read credentials from Secret, not literal values")
	}
	if !strings.Contains(read(t, "pvc.yaml"), "storage: 20Gi") {
		t.Error("backup PVC default size changed without updating docs")
	}
}
