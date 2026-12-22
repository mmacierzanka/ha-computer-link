VERSION ?= 0.1.0
PREFIX ?= /usr/local
DESTDIR ?=

BUILD := build
SYSUSERS := $(wildcard packaging/systemd/*.conf)
POLICIES := $(wildcard packaging/polkit/*.policy)
RULES := $(wildcard packaging/polkit/*.rules)

bindir := $(PREFIX)/bin
unitdir := $(PREFIX)/lib/systemd/system
sysusersdir := $(PREFIX)/lib/sysusers.d
actionsdir := $(PREFIX)/share/polkit-1/actions
rulesdir := $(PREFIX)/share/polkit-1/rules.d

TARGETS := build test lint install uninstall
.PHONY: $(TARGETS) $(TARGETS:%=%-daemon) $(TARGETS:%=%-gui) clean

build: build-daemon build-gui
test: test-daemon test-gui
lint: lint-daemon lint-gui
install: install-daemon install-gui
uninstall: uninstall-daemon uninstall-gui

build-daemon:
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o $(BUILD)/ha-pc-agentd ./cmd/ha-pc-agentd

test-daemon:
	go test ./...

lint-daemon:
	@out=$$(gofmt -l cmd internal) || exit 1; test -z "$$out" || { echo "Not formatted with gofmt:"; echo "$$out"; exit 1; }
	go vet ./...

# The install targets only copy what the build targets made, so that nothing is compiled as root.
install-daemon:
	install -Dm755 -t "$(DESTDIR)$(bindir)" $(BUILD)/ha-pc-agentd
	install -d "$(DESTDIR)$(unitdir)"
	sed 's|/usr/bin/ha-pc-agentd|$(bindir)/ha-pc-agentd|' packaging/systemd/ha-pc-agentd.service > "$(DESTDIR)$(unitdir)/ha-pc-agentd.service"
	chmod 644 "$(DESTDIR)$(unitdir)/ha-pc-agentd.service"
	install -Dm644 -t "$(DESTDIR)$(sysusersdir)" $(SYSUSERS)
	install -Dm644 -t "$(DESTDIR)$(actionsdir)" $(POLICIES)
	install -Dm644 -t "$(DESTDIR)$(rulesdir)" $(RULES)

uninstall-daemon:
	rm -f "$(DESTDIR)$(bindir)/ha-pc-agentd" "$(DESTDIR)$(unitdir)/ha-pc-agentd.service"
	rm -f $(foreach f,$(notdir $(SYSUSERS)),"$(DESTDIR)$(sysusersdir)/$(f)")
	rm -f $(foreach f,$(notdir $(POLICIES)),"$(DESTDIR)$(actionsdir)/$(f)")
	rm -f $(foreach f,$(notdir $(RULES)),"$(DESTDIR)$(rulesdir)/$(f)")

# Without /etc, autostart would land in /usr/local/etc, which desktops don't read.
build-gui:
	cmake -S gui -B $(BUILD)/gui -DCMAKE_BUILD_TYPE=Release -DAPP_VERSION=$(VERSION) \
		-DCMAKE_INSTALL_PREFIX="$(PREFIX)" -DCMAKE_INSTALL_SYSCONFDIR=/etc
	cmake --build $(BUILD)/gui --parallel

test-gui:
	QT_QPA_PLATFORM=offscreen ctest --test-dir $(BUILD)/gui --output-on-failure

lint-gui:
	desktop-file-validate $$(find gui -name '*.desktop')

install-gui:
	DESTDIR="$(DESTDIR)" cmake --install $(BUILD)/gui --prefix "$(PREFIX)"

# CMake writes the list of installed files during install, without DESTDIR.
uninstall-gui:
	@test -f $(BUILD)/gui/install_manifest.txt || { echo "Run 'make build-gui' and 'make install-gui' first to recreate the list of installed files."; exit 1; }
	while read -r f || [ -n "$$f" ]; do rm -f "$(DESTDIR)$$f"; done < $(BUILD)/gui/install_manifest.txt

clean:
	rm -rf $(BUILD)
