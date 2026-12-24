-- Subtasks written before their parent was filed stayed without a project.
UPDATE tasks SET project_id = (SELECT p.project_id FROM tasks p WHERE p.id = tasks.parent_id)
WHERE project_id IS NULL AND parent_id IS NOT NULL;
