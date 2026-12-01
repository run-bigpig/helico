ALTER TABLE conversations ADD COLUMN project_paths TEXT NOT NULL DEFAULT '[]';
   UPDATE conversations SET project_paths = json_array(workspace_path) WHERE managed_workspace = 0;
