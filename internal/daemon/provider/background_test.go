package provider

import "testing"

func TestEndlessCommands(t *testing.T) {
	for command, want := range map[string]bool{
		"npm run dev": true, "cd web && PORT=3000 npm run dev": true, "pnpm --dir web dev > /tmp/log 2>&1": true, "yarn start": true,
		"npx vite": true, "npx vite --host": true, "vite build": false, "python3 -m http.server 8000": true, "uv run uvicorn app:app --reload": true,
		"./manage.py test": false, "python manage.py runserver": true, "tail -n 50 -f app.log": true, "tail -5 app.log": false,
		"npx vitest --watch": true, "jest --watch=false": false, "docker compose -f dev.yml up": true, "docker compose up --exit-code-from tests": false,
		"tail -f app.log | grep -m 1 Ready": false, "timeout 60 npm run dev": false, "gh pr checks 12 --watch": false, "gh run watch 5": false,
		"npm run dev & sleep 5; npm test": false, "go test ./...": false, "npm run build:dev": false, "make start-tests": false,
		"until curl -s localhost; do sleep 1; done": false, "grep -r 'npm start' .": false, "sleep 60": false, "": false,
	} {
		if got := endless(command); got != want {
			t.Errorf("endless(%q) = %v, want %v", command, got, want)
		}
	}
}
