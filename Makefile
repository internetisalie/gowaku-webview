.PHONY: test helper harness build check-two-views

test:
	CGO_ENABLED=0 go test -v ./...

helper:
	bash scripts/build-helper.sh

harness:
	cd examples/two-views && CGO_ENABLED=0 go build -o ../../bin/two-views .

build: helper harness

check-two-views: build
	dbus-run-session -- xvfb-run -a bash examples/two-views/check.sh
