VERSION ?= 0.6.1
PREFIX ?= /usr/local
DESTDIR ?=

BUILD := build
SERVICES := ha-computer-linkd.service ha-computer-link-boot-next@.service
SOCKET := ha-computer-link-boot-next.socket
APP_ID := io.github.mmacierzanka.ha-computer-link

bindir := $(PREFIX)/bin
unitdir := $(PREFIX)/lib/systemd/system
sysusersdir := $(PREFIX)/lib/sysusers.d
actionsdir := $(PREFIX)/share/polkit-1/actions
rulesdir := $(PREFIX)/share/polkit-1/rules.d

TARGETS := build test lint install uninstall
.PHONY: $(TARGETS) $(TARGETS:%=%-daemon) $(TARGETS:%=%-gui) deb clean

build: build-daemon build-gui
test: test-daemon test-gui
lint: lint-daemon lint-gui
install: install-daemon install-gui
uninstall: uninstall-daemon uninstall-gui

# Without cgo Go doesn't resolve .local names through Avahi.
build-daemon:
	CGO_ENABLED=1 go build -trimpath -buildvcs=false -ldflags "-X main.version=$(VERSION)" -o $(BUILD)/ha-computer-linkd ./cmd/ha-computer-linkd

test-daemon:
	go test ./...

lint-daemon:
	@out=$$(gofmt -l cmd internal) || exit 1; test -z "$$out" || { echo "Not formatted with gofmt:"; echo "$$out"; exit 1; }
	go vet ./...

# The install targets only copy what the build targets made, so that nothing is compiled as root.
install-daemon:
	install -Dm755 -t "$(DESTDIR)$(bindir)" $(BUILD)/ha-computer-linkd
	install -d "$(DESTDIR)$(unitdir)"
	for unit in $(SERVICES); do \
		sed 's|/usr/bin/ha-computer-linkd|$(bindir)/ha-computer-linkd|' "packaging/systemd/$$unit" > "$(DESTDIR)$(unitdir)/$$unit" && \
		chmod 644 "$(DESTDIR)$(unitdir)/$$unit" || exit 1; \
	done
	install -Dm644 -t "$(DESTDIR)$(unitdir)" packaging/systemd/$(SOCKET)
	install -Dm644 packaging/systemd/ha-computer-link.sysusers "$(DESTDIR)$(sysusersdir)/ha-computer-link.conf"
	install -Dm644 -t "$(DESTDIR)$(actionsdir)" packaging/polkit/$(APP_ID).policy
	install -Dm644 -t "$(DESTDIR)$(rulesdir)" packaging/polkit/ha-computer-link.rules

uninstall-daemon:
	rm -f "$(DESTDIR)$(bindir)/ha-computer-linkd" $(patsubst %,"$(DESTDIR)$(unitdir)/%",$(SERVICES) $(SOCKET))
	rm -f "$(DESTDIR)$(sysusersdir)/ha-computer-link.conf" "$(DESTDIR)$(actionsdir)/$(APP_ID).policy" "$(DESTDIR)$(rulesdir)/ha-computer-link.rules"

# Without /etc, autostart would land in /usr/local/etc, which desktops don't read.
build-gui:
	cmake -S ui/qt -B $(BUILD)/gui -DCMAKE_BUILD_TYPE=Release -DAPP_VERSION=$(VERSION) \
		-DCMAKE_INSTALL_PREFIX="$(PREFIX)" -DCMAKE_INSTALL_SYSCONFDIR=/etc
	cmake --build $(BUILD)/gui --parallel

test-gui:
	QT_QPA_PLATFORM=offscreen ctest --test-dir $(BUILD)/gui --output-on-failure --no-tests=error

lint-gui:
	desktop-file-validate $$(find ui/qt -name '*.desktop')

install-gui:
	DESTDIR="$(DESTDIR)" cmake --install $(BUILD)/gui --prefix "$(PREFIX)"

# CMake writes the list of installed files during install, without DESTDIR.
uninstall-gui:
	@test -f $(BUILD)/gui/install_manifest.txt || { echo "Run 'make build-gui' and 'make install-gui' first to recreate the list of installed files."; exit 1; }
	while read -r f || [ -n "$$f" ]; do rm -f "$(DESTDIR)$$f"; done < $(BUILD)/gui/install_manifest.txt

# Builds the last commit, as packaging/arch does. The changelog is written here, so that the version stays in one place.
# After an earlier build: make clean deb
deb: src := $(BUILD)/deb/ha-computer-link
deb:
	mkdir -p $(BUILD)
	mkdir $(BUILD)/deb $(src)
	git archive HEAD | tar -x -C $(src)
	mv $(src)/packaging/debian $(src)/debian
	printf '%s\n' 'ha-computer-link ($(VERSION)) unstable; urgency=medium' '' '  * Release $(VERSION).' '' \
		" -- $$(sed -n 's/^Maintainer: //p' $(src)/debian/control)  $$(git log -1 --format=%aD)" > $(src)/debian/changelog
	cd $(src) && dpkg-buildpackage -b -us -uc

clean:
	rm -rf $(BUILD)
