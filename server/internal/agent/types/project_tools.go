package types

const ProjectArchiveReader = "router_read_archive"

// ProjectToolClass is shared by both adapters and the project send boundary.
// Recognition never grants a tool: the turn must also bind its exact handler.
func ProjectToolClass(name string) (read, write bool) {
	switch name {
	case ProjectArchiveReader, "router_read_file", "router_read_log", "router_read_git_diff", "project_find_files", "project_tasks", "project_peer_status",
		"router_list_attachments", "router_read_attachment", "router_view_image", "router_browser_inspect", "router_read_resource",
		"router_capabilities", "router_search_code", "router_git_inspect", "router_readonly_shell", "project_inspect", "router_validate_runflow", "router_read_node_session", "project_session_review_status":
		return true, false
	case "project_edit_document", "project_manage", "project_disposition", "project_session_review", "project_peer_create_task", "project_peer_select", "project_peer_edit_document", "project_create_task", "router_start_runflow", "project_record_acceptance", "project_complete_task", "project_archive_task", "project_request_repair", "project_control_node", "project_review", "project_schedule_check", "project_control_run":
		return false, true
	}
	return false, false
}
