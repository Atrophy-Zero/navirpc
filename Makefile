WASM := plugin.wasm
NDP := navirpc.ndp
LINT_VERSION := 2.16.0

build:
	cd plugin && GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o ../$(WASM) .

package: build
	rm -f $(NDP)
	python3 -c "import zipfile; z=zipfile.ZipFile('$(NDP)','w',zipfile.ZIP_DEFLATED); z.write('$(WASM)','plugin.wasm'); z.write('manifest.json','manifest.json'); z.close()"

test:
	go test ./internal/...

lint:
	@if [ "$$(golangci-lint version --short)" != "$(LINT_VERSION)" ]; then \
		echo "need golangci-lint $(LINT_VERSION) on PATH" >&2; exit 1; \
	fi
	golangci-lint run ./...
	GOOS=wasip1 GOARCH=wasm golangci-lint run ./plugin/...

setup:
	@# git has one hooks slot and whoever writes it last wins, ask who is here
	@# rather than grabbing it. probe the path the hooks resolve, never PATH,
	@# which needs a login profile containers dont run. an enrolled repo with
	@# no binary is a wiring fault, so that case fails rather than shadowing
	@if [ -x "$$HOME/.local/bin/vox-engine" ]; then \
		git config vox.projectHooks .githooks; \
		[ -n "$$(git config --local --get vox.enabled)" ] || git config vox.enabled true; \
		if [ "$$(git config --local --get core.hooksPath)" = ".githooks" ]; then \
			git config --unset core.hooksPath; \
		fi; \
	else \
		if [ -n "$$(git config --local --get vox.enabled)" ]; then \
			echo "this repo is enrolled and the vox binary is missing, fix the wiring, not the hook slot (checked $$HOME/.local/bin/vox-engine)"; exit 1; \
		fi; \
		git config core.hooksPath .githooks; \
	fi

hygiene:
	@stray=$$(find . -name '*.go' -not -path './internal/*' -not -path './plugin/*' -not -path './.git/*') || exit 1; \
	if [ -n "$$stray" ]; then echo "go files outside internal/ and plugin/: $$stray" >&2; exit 1; fi
	@bins=$$(git ls-files '*.wasm' '*.ndp') || exit 1; \
	if [ -n "$$bins" ]; then echo "tracked binaries: $$bins" >&2; exit 1; fi

clean:
	rm -f $(WASM) $(NDP)

.PHONY: build package test lint setup hygiene clean
