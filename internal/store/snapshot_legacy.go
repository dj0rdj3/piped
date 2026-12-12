package store

// Frozen positional layout written by beta7's logical snapshot format 1.
// Keep it unchanged: newer schemas import these named columns and let their
// additive migrations supply defaults for fields absent from older backups.
var legacySnapshotColumns = map[string]string{ // #nosec G101 -- Immutable beta7 SQL column names, not credential values.
	"users":                    "id,username,password_hash,accent_color,terminal_font,terminal_font_size,created_at",
	"encryption_settings":      "id,verification",
	"credentials":              "id,name,public_key,fingerprint,algorithm,has_passphrase,encrypted_secret,created_at",
	"hosts":                    "id,name,address,port,username,credential_id,encrypted_password,run_as_sudo,encrypted_sudo_password,tags,version,created_at",
	"jobs":                     "id,name,script,execution_mode,stop_on_failure,version,created_at,run_as_sudo,schedule_cron,schedule_enabled,schedule_after,last_schedule_minute",
	"job_hosts":                "job_id,host_id,position",
	"job_secrets":              "job_id,name,encrypted_value",
	"runs":                     "run_sequence,id,job_id,job_name,script,execution_mode,stop_on_failure,status,started_at,finished_at,run_as_sudo,run_source,scheduled_at",
	"run_hosts":                "run_id,host_id,name,address,port,position,status,message,exit_code,started_at,finished_at",
	"run_output":               "id,run_id,host_id,data",
	"ssh_host_keys":            "host_id,address,port,public_key",
	"notification_targets":     "id,name,method,body,content_type,enabled,default_enabled,version,target_type,endpoint",
	"job_notification_targets": "job_id,target_id",
	"notification_secrets":     "target_id,name,encrypted_value",
	"run_output_archives":      "run_id,host_id,first_id,last_id,data",
	"job_host_tags":            "job_id,tag",
	"job_host_exclusions":      "job_id,host_id",
	"run_admissions":           "user_id,request_id,run_id,job_id,job_version",
	"list_entries":             "kind,id,owner_id,name_key,search_text,host_search",
	"list_tags":                "kind,id,tag",
	"list_state":               "version",
	"host_tags":                "host_id,tag",
	"plugin_settings":          "plugin_id,version",
	"plugin_connection_trust":  "plugin_id,verification",
	"plugin_secrets":           "plugin_id,name,encrypted_value",
	"plugin_schedules":         "plugin_id,package_hash,action,owner_id,scopes,interval_minutes,enabled,next_run,version",
	"plugin_hosts":             "plugin_id,source,remote_id,host_id",
	"plugin_action_reports":    "plugin_id,action,target_id,owner_id,package_hash,version,attempt_id,runtime_id,state,started_at,finished_at,notification",
	"plugin_configurations":    "id,plugin_id,name",
	"plugin_removed_defaults":  "plugin_id",
	"api_keys":                 "id,user_id,name,token_hash,scopes,created_at,expires_at,purpose",
}
