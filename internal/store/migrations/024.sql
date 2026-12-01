DELETE FROM tasks WHERE session_id IS NOT NULL
     AND id NOT IN (SELECT task_id FROM conversations WHERE task_id IS NOT NULL);
   DELETE FROM agent_runs WHERE view = 'terminal';
   DELETE FROM conversations WHERE id IN (SELECT conversation_id FROM conversation_stages WHERE mode = 'tui')
     AND id NOT IN (SELECT conversation_id FROM conversation_stages WHERE mode = 'chat');
   UPDATE conversations SET session_id = NULL
     WHERE session_id IN (SELECT session_id FROM conversation_stages WHERE mode = 'tui');
   DELETE FROM conversation_stages WHERE mode = 'tui';
   DROP INDEX tasks_session;
   DROP INDEX tasks_refine_session;
   ALTER TABLE tasks DROP COLUMN session_id;
   ALTER TABLE tasks DROP COLUMN refine_session_id;
   ALTER TABLE tasks DROP COLUMN proposal;
   ALTER TABLE tasks DROP COLUMN previous_details;
   ALTER TABLE tasks DROP COLUMN last_exit;
   ALTER TABLE conversations DROP COLUMN output_offset;
   ALTER TABLE conversation_stages DROP COLUMN mode;
   ALTER TABLE agent_runs DROP COLUMN view;
   ALTER TABLE agent_runs DROP COLUMN exit_code;
