#include "testhelpers.h"
#include "texts.h"
#include "translations.h"

#include <QAccessible>
#include <QApplication>
#include <QCheckBox>
#include <QComboBox>
#include <QDesktopServices>
#include <QImage>
#include <QLayout>
#include <QLibraryInfo>
#include <QScreen>
#include <QScrollArea>
#include <QScrollBar>
#include <QSignalSpy>
#include <QSpinBox>
#include <QTabBar>
#include <QTranslator>
#include <QWindow>

using namespace std::chrono_literals;

namespace
{
const QString WindowsId(64, u'a');
const QString ArchId(64, u'b');

QJsonObject system(const QString &agentId, const QString &name, const QJsonValue &suggested = {})
{
    return {{u"agent_id"_s, agentId}, {u"name"_s, name}, {u"suggested_boot_entry"_s, suggested}};
}

QJsonObject entry(const QString &id, const QString &number, const QString &name)
{
    return {{u"id"_s, id}, {u"number"_s, number}, {u"name"_s, name}};
}

const QJsonArray Entries{entry(u"e0"_s, u"0000"_s, u"Windows Boot Manager"_s), entry(u"e1"_s, u"0001"_s, u"Linux"_s),
                         entry(u"e2"_s, u"0002"_s, u"Linux"_s)};

QByteArray json(const QJsonObject &object)
{
    return QJsonDocument(object).toJson(QJsonDocument::Compact);
}

QByteArray systemsAnswer(const QJsonValue &systems, const QJsonValue &entries = Entries)
{
    return json({{u"systems"_s, systems}, {u"boot_entries"_s, entries}});
}

QByteArray settingsWith(const QJsonObject &bootEntries)
{
    return json({{u"shutdown_delay_seconds"_s, 15}, {u"restart_delay_seconds"_s, 15},
                 {u"restart_into_delay_seconds"_s, 15}, {u"allow_notifications"_s, true},
                 {u"boot_entries"_s, bootEntries}});
}

QStringList itemsOf(const QComboBox *list)
{
    QStringList items;
    for (int i = 0; i < list->count(); ++i)
        items << list->itemText(i);
    return items;
}
}

// Takes the place of the browser.
class UrlCatcher : public QObject
{
    Q_OBJECT

public:
    UrlCatcher() { QDesktopServices::setUrlHandler(u"https"_s, this, "open"); }
    ~UrlCatcher() override { QDesktopServices::unsetUrlHandler(u"https"_s); }

    Q_INVOKABLE void open(const QUrl &url) { opened = url; }

    QUrl opened;
};

// What needs neither the service control nor the notifications of a platform.
class TestShared : public QObject
{
    Q_OBJECT

private Q_SLOTS:
    void init()
    {
        m_daemon.reset(); // removes its socket, so it has to go first
        m_daemon = std::make_unique<FakeDaemon>(socketPath());
        m_daemon->responses = {{u"GET /v1/settings"_s, {200, Settings}}};
        journal.clear();
    }

    void cleanupTestCase() { m_daemon.reset(); }

    void eventsAcrossChunks()
    {
        m_daemon->sendFirstEvent = false;
        AgentClient client(socketPath());
        QSignalSpy changed(&client, &AgentClient::changed);
        client.connectToAgent();
        QTRY_COMPARE(m_daemon->streams(), 1);

        const QByteArray event = m_daemon->event();
        for (const char byte : event)
            sendChunk(QByteArray(1, byte));
        QTRY_COMPARE(changed.count(), 1);
        QVERIFY(client.isConnected());
        QCOMPARE(client.status(), m_daemon->status);

        // The end of one event, a comment, a whole event and the start of another in one chunk.
        sendChunk(event.first(20));
        sendChunk(event.sliced(20) + ": keepalive\n\n" + event + event.first(30));
        QTRY_COMPARE(changed.count(), 3);
        sendChunk(event.sliced(30));
        QTRY_COMPARE(changed.count(), 4);

        sendChunk("data: broken\n\n");
        QTest::qWait(50);
        QCOMPARE(changed.count(), 4);
        QVERIFY(client.isConnected());
    }

    void reconnects()
    {
        AgentClient client(socketPath());
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());

        m_daemon->drop();
        QTRY_VERIFY(!client.isConnected());
        QVERIFY(!client.status().isEmpty());
        QTRY_VERIFY(client.isConnected());

        m_daemon->stop();
        QTRY_VERIFY(!client.isConnected());
        QTest::qWait(2500); // at least one attempt fails
        m_daemon->start();
        QTRY_VERIFY(client.isConnected());
    }

    void connectsAfterRefusedStreams()
    {
        m_daemon->refusedStreams = 2;
        AgentClient client(socketPath());
        client.connectToAgent();
        QTRY_COMPARE(m_daemon->refusedStreams, 1);
        QVERIFY(!client.isConnected());
        QTRY_VERIFY_WITH_TIMEOUT(client.isConnected(), 10s);
    }

    void connectsAfterManyFailedAttempts()
    {
        m_daemon->stop();
        AgentClient client(socketPath());
        for (int i = 0; i < 8; ++i) {
            client.connectToAgent();
            QTest::qWait(100);
        }
        m_daemon->start();
        QTRY_VERIFY(client.isConnected());
    }

    void reconnectsAfterSilence()
    {
        AgentClient client(socketPath(), 600ms);
        QSignalSpy changed(&client, &AgentClient::changed);
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        for (int i = 0; i < 4; ++i) {
            QTest::qWait(300);
            m_daemon->sendRaw(": keepalive\n\n");
        }
        QVERIFY(client.isConnected());
        QCOMPARE(changed.count(), 1);

        QTRY_VERIFY(!client.isConnected());
        QTRY_VERIFY(client.isConnected());
    }

    void errorCodes_data()
    {
        QTest::addColumn<QString>("text");
        QTest::newRow("invalid_delay") << u"between 5 and 600"_s;
        QTest::newRow("invalid_boot_entry") << u"Choose again"_s;
        QTest::newRow("invalid_url") << u"https://ha.example.com"_s;
        QTest::newRow("invalid_code") << u"8 digits"_s;
        QTest::newRow("already_paired") << u"Reconfigure > Pair again or replace a system"_s;
        QTest::newRow("invalid_request") << u"Update"_s;
        QTest::newRow("invalid_key") << u"Pair it once more"_s;
        QTest::newRow("not_ready") << u"still starting"_s;
        QTest::newRow("agent_outdated") << u"on this computer"_s;
        QTest::newRow("integration_outdated") << u"Update HA Computer Link there"_s;
        QTest::newRow("websocket_blocked") << u"WebSocket"_s;
#ifdef Q_OS_WIN
        QTest::newRow("replaced") << u"MachineGuid"_s;
#else
        QTest::newRow("replaced") << u"/etc/machine-id"_s;
#endif
        QTest::newRow("protocol_error") << u"update"_s;
        QTest::newRow("connection_lost") << u"interrupted"_s;
        QTest::newRow("cannot_resolve") << u"no server with this name"_s;
        QTest::newRow("cannot_connect") << u"doesn't answer"_s;
        QTest::newRow("certificate_untrusted") << u"disable and enable the service"_s;
        QTest::newRow("certificate_expired") << u"clock"_s;
        QTest::newRow("certificate_name") << u"another name"_s;
        QTest::newRow("not_https") << u"HTTPS"_s;
        QTest::newRow("redirected") << u"final address"_s;
        QTest::newRow("integration_not_found") << u"is installed"_s;
        QTest::newRow("address_blocked") << u"ip_bans.yaml"_s;
        QTest::newRow("unexpected_response") << u"isn't Home Assistant"_s;
        QTest::newRow("not_connected") << u"no connection to Home Assistant"_s;
        QTest::newRow("unknown_notification") << u"can't be answered any more"_s;
        QTest::newRow("internal") << u"For the log"_s;
    }

    void errorCodes()
    {
        QFETCH(const QString, text);
        const QString code = QString::fromLatin1(QTest::currentDataTag());
        const QString message = Texts::error(code, u"For the log"_s);
        QVERIFY2(message.contains(text), qPrintable(message));
        QCOMPARE(message.contains(u"For the log"), code == u"internal");
    }

    void shutdownTime_data()
    {
        QTest::addColumn<QString>("time");
        QTest::newRow("C") << u"20:15:30"_s;
        QTest::newRow("pl_PL") << u"20:15:30"_s;
        QTest::newRow("fi_FI") << u"20.15.30"_s;
        QTest::newRow("fr_CA") << u"20 h 15 min 30 s"_s;
        QTest::newRow("zh_CN") << u"20:15:30"_s;
    }

    void shutdownTime()
    {
        QFETCH(const QString, time);
        QLocale::setDefault(QLocale(QString::fromLatin1(QTest::currentDataTag())));
        const QString text = Texts::shutdownTime(QDateTime(QDate::currentDate(), QTime(20, 15, 30)));
        QLocale::setDefault(QLocale::system());
        QCOMPARE(QString(text).replace(QChar(0xa0), u' ').replace(QChar(0x202f), u' '), time);
    }

    void shutdownTimeHasNoLeftovers()
    {
        const auto locales =
            QLocale::matchingLocales(QLocale::AnyLanguage, QLocale::AnyScript, QLocale::AnyTerritory);
        for (const QLocale &locale : locales) {
            QLocale::setDefault(locale);
            const QString text = Texts::shutdownTime(QDateTime(QDate::currentDate(), QTime(20, 15, 30)));
            QVERIFY2(!u",()[]"_s.contains(text.front()) && !u",()[]"_s.contains(text.back()),
                     qPrintable(locale.name() + u' ' + text));
        }
        QLocale::setDefault(QLocale::system());
    }

    void translations()
    {
        const auto cleanup = qScopeGuard([] { qDeleteAll(qApp->findChildren<QTranslator *>()); });
        installTranslations({u"de-DE"_s, u"en-US"_s, u"pl-PL"_s});
        QCOMPARE(Texts::waiting(), u"Waiting for authorization…"_s);
        installTranslations({u"de-DE"_s, u"pl-PL"_s, u"en-US"_s});
        QCOMPARE(Texts::waiting(), u"Oczekiwanie na autoryzację…"_s);
        if (!QFile::exists(QLibraryInfo::path(QLibraryInfo::TranslationsPath) + u"/qt_pl.qm"_s))
            QSKIP("The translations of Qt aren't installed");
        QCOMPARE(QCoreApplication::translate("QPlatformTheme", "Cancel"), u"Anuluj"_s);
    }

    void statusTexts()
    {
        const QDateTime now = QDateTime::fromString(u"2026-12-22T20:15:20Z"_s, Qt::ISODate);
        const auto connection = [](const QJsonObject &status) {
            return Texts::connection(status[u"home_assistant"].toObject());
        };
        QCOMPARE(connection(NotPaired), u"Not paired"_s);
        QCOMPARE(connection(homeAssistant(u"connecting"_s)), u"Connecting…"_s);
        QVERIFY(connection(homeAssistant(u"connecting"_s, Url, u"cannot_connect"_s)).startsWith(u"Not connected"));
        QVERIFY(connection(homeAssistant(u"connected"_s)).startsWith(u"Connected since"));

        QVERIFY(Texts::isUnencrypted(u"http://ha.example.com"_s));
        QVERIFY(Texts::isUnencrypted(u" HTTP://ha.example.com"_s));
        QVERIFY(!Texts::isUnencrypted(u"https://ha.example.com"_s));
        QVERIFY(!Texts::isUnencrypted(u"http"_s));

        QVERIFY(Texts::countdown(now.addSecs(12), now, false).endsWith(u"in 12 s"));
        QVERIFY(Texts::countdown(now.addSecs(245), now, true).endsWith(u"in 4 min 5 s"));
        QVERIFY(Texts::countdown(now.addSecs(7260), now, false).endsWith(u"in 2 h 1 min"));
        QVERIFY(Texts::countdown(now.addSecs(-1), now, true).endsWith(u"in 0 s"));

        QCOMPARE(Texts::shortCountdown(99), u"99"_s);
        QCOMPARE(Texts::shortCountdown(100), u"2m"_s);
        QCOMPARE(Texts::shortCountdown(300), u"5m"_s);
        QCOMPARE(Texts::shortCountdown(5969), u"99m"_s);
        QCOMPARE(Texts::shortCountdown(5970), u"2h"_s);

        const auto wake = [](const QString &type, const QString &state) {
            return Texts::wakeOnLan({{u"network"_s, QJsonObject{{u"type"_s, type}, {u"wake_on_lan"_s, state}}}});
        };
        QVERIFY(wake(u"ethernet"_s, u"enabled"_s).startsWith(u"Enabled"));
        QVERIFY(wake(u"ethernet"_s, u"disabled"_s).contains(u"docs/install.md"));
        QVERIFY(wake(u"ethernet"_s, u"unknown"_s).startsWith(u"Unknown"));
        QVERIFY(wake(u"wifi"_s, u"enabled"_s).contains(u"cable"));
        QVERIFY(Texts::wakeOnLan({{u"network"_s, QJsonValue::Null}}).contains(u"no network connection"));
    }

    void keepsEditsAcrossReconnect()
    {
        Fixture app;
        app.window.present();
        auto *delay = app.window.findChild<QSpinBox *>();
        QTRY_VERIFY(delay->isEnabled());
        delay->setValue(45);
        journal.clear();
        // Changed elsewhere, by a daemon that knows a field more.
        m_daemon->responses[u"GET /v1/settings"_s].body =
            R"({"shutdown_delay_seconds":20,"allow_unlock":true,"new":1})";
        m_daemon->drop();
        QTRY_VERIFY(journal.contains(u"GET /v1/settings"));
        QTRY_VERIFY(delay->isEnabled());
        QCOMPARE(delay->value(), 45);
        QTRY_VERIFY(checkBox(&app.window, u"unlock"_s)->isChecked());

        journal.clear();
        button(&app.window, u"Save"_s)->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"shutdown_delay_seconds\":45}"_s});

        app.window.close();
        app.window.present();
        QCOMPARE(delay->value(), 20);
        QVERIFY(!button(&app.window, u"Save"_s)->isEnabled());

        app.window.showMinimized();
        app.window.present();
        QVERIFY(!app.window.isMinimized());
    }

    // Changed elsewhere while the window was in the background.
    void activationReadsSettings()
    {
        Fixture app;
        app.window.present();
        auto *delay = app.window.findChild<QSpinBox *>();
        QTRY_VERIFY(delay->isEnabled());
        QTRY_VERIFY(app.window.isActiveWindow());
        const auto change = [&](const QByteArray &settings) {
            journal.clear();
            m_daemon->responses[u"GET /v1/settings"_s].body = settings;
            QEvent activated(QEvent::WindowActivate);
            QApplication::sendEvent(&app.window, &activated);
        };
        change(R"({"shutdown_delay_seconds":20,"allow_unlock":false})");
        QTRY_COMPARE(delay->value(), 20);
        QCOMPARE(journal, QStringList{u"GET /v1/settings"_s});
        QVERIFY(!button(&app.window, u"Save"_s)->isEnabled());

        // What the user has changed stays, also a number that isn't complete.
        auto *allow = checkBox(&app.window, u"unlock"_s);
        delay->setValue(45);
        change(R"({"shutdown_delay_seconds":30,"allow_unlock":true})");
        QTRY_VERIFY(allow->isChecked());
        QCOMPARE(delay->value(), 45);
        delay->setValue(30);
        delay->findChild<QLineEdit *>()->setText(u"4 s"_s);
        change(R"({"shutdown_delay_seconds":25,"allow_unlock":false})");
        QTRY_VERIFY(!allow->isChecked());
        QCOMPARE(delay->cleanText(), u"4"_s);
        QVERIFY(!button(&app.window, u"Save"_s)->isEnabled());
        delay->interpretText(); // as when the field loses the focus
        change(R"({"shutdown_delay_seconds":25,"allow_unlock":false})");
        QTRY_COMPARE(delay->value(), 25);
    }

    void addressIsAlignedWithLabels()
    {
        Fixture app;
        app.window.present();
        QTRY_VERIFY(shows(&app.window, u"Connected since"_s));
        // The first column with text in it.
        const auto textStart = [&app](QWidget *value) {
            QImage image(value->size(), QImage::Format_ARGB32_Premultiplied);
            image.fill(Qt::transparent);
            value->render(&image, {}, {}, QWidget::DrawChildren);
            for (int x = 0; x < image.width(); ++x) {
                for (int y = 0; y < image.height(); ++y) {
                    if (qAlpha(image.pixel(x, y)))
                        return value->mapTo(&app.window, QPoint(x, 0)).x();
                }
            }
            return -1;
        };
        QLabel *state = nullptr;
        const auto labels = app.window.findChildren<QLabel *>();
        for (QLabel *label : labels) {
            if (label->text().startsWith(u"Connected since"))
                state = label;
        }
        auto *address = field(&app.window, u"Address:"_s);
        address->clearFocus();
        state->setText(address->text()); // the same first letter
        QTest::qWait(100);
        QVERIFY(textStart(state) > 0);
        QCOMPARE(textStart(address), textStart(state));
    }

    void wakeOnLanSection()
    {
        const auto setNetwork = [this](const QString &type) {
            m_daemon->setStatus({{u"network"_s, QJsonObject{{u"interface"_s, u"eth0"_s},
                                                           {u"mac"_s, u"aa:bb:cc:dd:ee:ff"_s},
                                                           {u"type"_s, type},
                                                           {u"wake_on_lan"_s, u"unknown"_s}}}});
        };
        setNetwork(u"ethernet"_s);
        Fixture app;
        app.window.present();
        QTRY_VERIFY(app.client.isConnected());
        app.window.findChild<QTabWidget *>()->setCurrentIndex(1);
        QVERIFY(shows(&app.window, u"aa:bb:cc:dd:ee:ff"_s));
        QVERIFY(!shows(&app.window, u"needs a cable"_s));
#ifdef Q_OS_WIN
        QVERIFY(!shows(&app.window, u"State:"_s));
        QVERIFY(!shows(&app.window, u"Unknown"_s));
#else
        QVERIFY(shows(&app.window, u"State:"_s));
        QVERIFY(shows(&app.window, u"the network card doesn't report it"_s));
#endif
        setNetwork(u"wifi"_s);
        QTRY_VERIFY(shows(&app.window, u"needs a cable"_s));
    }

    void pairingDialogClosedWhileWaiting()
    {
        Fixture app;
        app.window.present();
        QTRY_VERIFY(app.client.isConnected());
        button(&app.window, u"Pair again…"_s)->click();
        QPointer<PairingDialog> dialog = pairingDialog(app.window);
        QCOMPARE(field(dialog, u"Address:"_s)->text(), Url);
        QTRY_VERIFY(field(dialog, u"Code:"_s)->hasFocus());
        m_daemon->hold = true;
        submitPairing(app.window, Url, u"12345678"_s);
        QTRY_VERIFY(m_daemon->isHolding());
        QTest::keyClick(dialog, Qt::Key_Escape);
        QTRY_VERIFY(!dialog);
        QVERIFY(shows(&app.window, u"Waiting for authorization"_s));
        QVERIFY(!button(&app.window, u"Pair again…"_s)->isEnabled());
        m_daemon->release({502, apiError("certificate_name")});
        QTRY_VERIFY(shows(&app.window, u"for another name"_s));
        QVERIFY(button(&app.window, u"Pair again…"_s)->isEnabled());
    }

    void choosesBootEntries()
    {
        m_daemon->responses[u"GET /v1/settings"_s].body = settingsWith({{u"removed"_s, u"kept"_s}});
        m_daemon->responses[u"GET /v1/systems"_s] = {
            200, systemsAnswer(QJsonArray{system(WindowsId, u"Windows"_s, u"e0"_s), system(ArchId, u"R&D <b>x</b>"_s)})};
        Fixture app;
        app.window.present();
        const auto lists = [&app] { return app.window.findChildren<QComboBox *>(); };
        QTRY_COMPARE(lists().size(), 2);
        openTab(&app.window, u"Other systems"_s);
        QVERIFY(shows(&app.window, u"Restart into R&D <b>x</b>"_s));
        QCOMPARE(lists()[1]->accessibleName(), u"Restart into R&D <b>x</b>"_s);
        QVERIFY(!shows(&app.window, u"The button and the name"_s));
        QVERIFY(shows(&app.window, u"last started from"_s));
        QCOMPARE(itemsOf(lists()[0]), (QStringList{u"Not chosen"_s, u"Windows Boot Manager (suggested)"_s,
                                                   u"0001: Linux"_s, u"0002: Linux"_s}));
        QCOMPARE(itemsOf(lists()[1])[1], u"Windows Boot Manager"_s);

        // A suggestion selects nothing, so saving another setting doesn't save it.
        QAbstractButton *save = button(&app.window, u"Save"_s);
        QCOMPARE(lists()[0]->currentIndex(), 0);
        QVERIFY(!save->isEnabled());
        auto *delay = app.window.findChild<QSpinBox *>();
        delay->setValue(30);
        journal.clear();
        save->click();
        QTRY_COMPARE(journal.value(0), u"PATCH /v1/settings {\"shutdown_delay_seconds\":30}"_s);
        delay->setValue(15);

        // The stored choice of a system that isn't there is sent back as it was.
        lists()[0]->setCurrentIndex(1);
        QTRY_VERIFY(save->isEnabled());
        const QJsonObject chosen{{u"removed"_s, u"kept"_s}, {WindowsId, u"e0"_s}};
        m_daemon->responses[u"PATCH /v1/settings"_s] = {200, settingsWith(chosen)};
        journal.clear();
        lists()[0]->setFocus();
        save->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings "_s
                                          + QString::fromUtf8(json({{u"boot_entries"_s, chosen}}))});
        QTRY_VERIFY(shows(&app.window, u"Saved."_s));
        QVERIFY(!save->isEnabled());
        QCOMPARE(lists()[0]->currentIndex(), 1);
        QVERIFY(lists()[0]->hasFocus());

        lists()[0]->setCurrentIndex(0);
        journal.clear();
        save->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"boot_entries\":{\"removed\":\"kept\"}}"_s});
    }

    void systemsWithoutAName()
    {
        // As Home Assistant names them until they connect. The name of this computer is my-pc.
        const QJsonObject first = system(WindowsId, u"MY-PC"_s);
        const QJsonObject second = system(ArchId, u"my-pc 2"_s);
        const QJsonObject named = system(QString(64, u'c'), u"my-pc (Windows)"_s);
        m_daemon->responses[u"GET /v1/settings"_s].body = settingsWith({});
        const auto namesFor = [this](const QJsonArray &systems) {
            m_daemon->responses[u"GET /v1/systems"_s] = {200, systemsAnswer(systems)};
            Fixture app;
            app.window.present();
            QStringList names;
            if (!QTest::qWaitFor([&app] { return !app.window.findChildren<QComboBox *>().isEmpty(); }))
                return names;
            openTab(&app.window, u"Other systems"_s);
            const auto lists = app.window.findChildren<QComboBox *>();
            for (const QComboBox *list : lists) {
                if (shows(&app.window, list->accessibleName()))
                    names << list->accessibleName();
                if (!list->accessibleDescription().isEmpty() && shows(&app.window, list->accessibleDescription()))
                    names << u"note"_s;
            }
            return names;
        };
        QCOMPARE(namesFor({second, named}), (QStringList{u"Restart into another system"_s, u"note"_s,
                                                        u"Restart into my-pc (Windows)"_s}));
        QCOMPARE(namesFor({first, named, second}),
                 (QStringList{u"Restart into another system (1)"_s, u"note"_s, u"Restart into my-pc (Windows)"_s,
                              u"Restart into another system (2)"_s, u"note"_s}));
        QCOMPARE(namesFor({named}), QStringList{u"Restart into my-pc (Windows)"_s});
    }

    void bootEntriesChangeMeanwhile()
    {
        m_daemon->responses[u"GET /v1/settings"_s].body = settingsWith({{WindowsId, u"gone"_s}});
        m_daemon->responses[u"GET /v1/systems"_s] = {
            200, systemsAnswer(QJsonArray{system(WindowsId, u"Windows"_s), system(ArchId, u"Arch"_s)})};
        Fixture app;
        app.window.present();
        const auto lists = [&app] { return app.window.findChildren<QComboBox *>(); };
        QTRY_COMPARE(lists().size(), 2);
        QAbstractButton *save = button(&app.window, u"Save"_s);
        QCOMPARE(lists()[0]->currentText(), u"The chosen entry no longer exists"_s);
        QVERIFY(!save->isEnabled());

        // What the user has chosen stays while it is possible.
        const auto change = [&](const QByteArray &answer) {
            journal.clear();
            m_daemon->responses[u"GET /v1/systems"_s].body = answer;
            QEvent activated(QEvent::WindowActivate);
            QApplication::sendEvent(&app.window, &activated);
            QTRY_VERIFY(journal.contains(u"GET /v1/systems"));
            QTest::qWait(50);
        };
        lists()[0]->setCurrentIndex(2);
        QCOMPARE(lists()[0]->currentData().toString(), u"e0"_s);
        lists()[1]->setCurrentIndex(2);
        QCOMPARE(lists()[1]->currentData().toString(), u"e1"_s);
        change(systemsAnswer(QJsonArray{system(ArchId, u"Arch"_s), system(WindowsId, u"Windows"_s)},
                             QJsonArray{Entries[0]}));
        QCOMPARE(lists().size(), 2);
        QCOMPARE(lists()[0]->currentIndex(), 0);
        QCOMPARE(lists()[1]->currentData().toString(), u"e0"_s);

        // The service knows better.
        m_daemon->responses[u"PATCH /v1/settings"_s] = {422, apiError("invalid_boot_entry")};
        journal.clear();
        save->click();
        QTRY_VERIFY(shows(&app.window, u"Choose again"_s));
        QCOMPARE(currentTab(&app.window), u"Other systems"_s);
        QTRY_VERIFY(journal.contains(u"GET /v1/systems"));

        change(systemsAnswer(QJsonArray{system(WindowsId, u"Windows"_s)}, QJsonArray()));
        QVERIFY(shows(&app.window, u"no boot entry that can be chosen"_s));
        QCOMPARE(itemsOf(lists()[0]), (QStringList{u"Not chosen"_s, u"The chosen entry no longer exists"_s}));

        // The stored choices stay when the lists are unknown.
        change(systemsAnswer(QJsonValue::Null));
        QVERIFY(lists().isEmpty());
        QVERIFY(!save->isEnabled());
    }

    void separateCountdownsAndNotifications()
    {
        m_daemon->responses[u"GET /v1/settings"_s].body = json(
            {{u"shutdown_delay_seconds"_s, 15}, {u"restart_delay_seconds"_s, 25},
             {u"restart_into_delay_seconds"_s, 45}, {u"allow_notifications"_s, true},
             {u"allow_unlock"_s, false}, {u"boot_entries"_s, QJsonObject{}}});
        m_daemon->responses[u"GET /v1/systems"_s] = {200, systemsAnswer(QJsonArray())};
        Fixture app;
        app.window.present();
        auto *allowNotifications = checkBox(&app.window, u"notifications from Home Assistant"_s);
        QTRY_VERIFY(allowNotifications->isEnabled());
        QVERIFY(allowNotifications->isVisible());
        QVERIFY(allowNotifications->isChecked());
        QVERIFY(shows(&app.window, u"Warnings about a shutdown or restart are always shown."_s));

        // Disabling notifications sends only allow_notifications.
        QAbstractButton *save = button(&app.window, u"Save"_s);
        m_daemon->responses[u"PATCH /v1/settings"_s] = {
            200, json({{u"shutdown_delay_seconds"_s, 15}, {u"restart_delay_seconds"_s, 25},
                       {u"restart_into_delay_seconds"_s, 45}, {u"allow_notifications"_s, false},
                       {u"allow_unlock"_s, false}, {u"boot_entries"_s, QJsonObject{}}})};
        allowNotifications->click();
        journal.clear();
        save->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"allow_notifications\":false}"_s});
        QTRY_VERIFY(!allowNotifications->isChecked());
        QVERIFY(!save->isEnabled());

        // Without other systems, System switch countdown is hidden and its value isn't sent.
        app.window.findChild<QTabWidget *>()->setCurrentIndex(1);
        auto *shutdownDelay = spinBox(&app.window, u"Shutdown countdown:"_s);
        auto *restartDelay = spinBox(&app.window, u"Restart countdown:"_s);
        auto *restartIntoDelay = spinBox(&app.window, u"System switch countdown:"_s);
        QVERIFY(shutdownDelay->isVisible());
        QVERIFY(restartDelay->isVisible());
        QVERIFY(!restartIntoDelay->isVisible());
        QCOMPARE(shutdownDelay->value(), 15);
        QCOMPARE(restartDelay->value(), 25);

        restartDelay->setValue(30);
        m_daemon->responses[u"PATCH /v1/settings"_s] = {
            200, json({{u"shutdown_delay_seconds"_s, 15}, {u"restart_delay_seconds"_s, 30},
                       {u"restart_into_delay_seconds"_s, 45}, {u"allow_notifications"_s, false},
                       {u"allow_unlock"_s, false}, {u"boot_entries"_s, QJsonObject{}}})};
        journal.clear();
        save->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"restart_delay_seconds\":30}"_s});

        // Once another system exists, System switch countdown appears with its stored value.
        m_daemon->responses[u"GET /v1/systems"_s] = {200, systemsAnswer(QJsonArray{system(WindowsId, u"Windows"_s)})};
        QEvent activated(QEvent::WindowActivate);
        QApplication::sendEvent(&app.window, &activated);
        QTRY_VERIFY(restartIntoDelay->isVisible());
        QCOMPARE(restartIntoDelay->value(), 45);
        restartIntoDelay->setValue(90);
        journal.clear();
        save->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"restart_into_delay_seconds\":90}"_s});
    }

    void oldServiceWithoutNewSettings()
    {
        m_daemon->responses[u"GET /v1/settings"_s].body =
            R"({"shutdown_delay_seconds":20,"allow_unlock":false,"boot_entries":{}})";
        m_daemon->responses[u"GET /v1/systems"_s] = {200, systemsAnswer(QJsonArray{system(WindowsId, u"Windows"_s)})};
        Fixture app;
        app.window.present();
        auto *shutdownDelay = spinBox(&app.window, u"Shutdown countdown:"_s);
        QTRY_VERIFY(shutdownDelay->isEnabled());
        QCOMPARE(shutdownDelay->value(), 20);
        QVERIFY(!checkBox(&app.window, u"notifications from Home Assistant"_s)->isVisible());
        app.window.findChild<QTabWidget *>()->setCurrentIndex(1);
        QVERIFY(shutdownDelay->isVisible());
        QVERIFY(!spinBox(&app.window, u"Restart countdown:"_s)->isVisible());
        QVERIFY(!spinBox(&app.window, u"System switch countdown:"_s)->isVisible());
        shutdownDelay->setValue(30);
        m_daemon->responses[u"PATCH /v1/settings"_s] = {
            200, R"({"shutdown_delay_seconds":30,"allow_unlock":false,"boot_entries":{}})"};
        journal.clear();
        button(&app.window, u"Save"_s)->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"shutdown_delay_seconds\":30}"_s});
    }

    void noSystemsToChooseFor_data()
    {
        QTest::addColumn<QJsonObject>("status");
        QTest::addColumn<QByteArray>("answer");
        QTest::addColumn<QString>("text");
        const QJsonObject connected = homeAssistant(u"connected"_s);
        QTest::newRow("no UEFI") << connected << systemsAnswer(QJsonArray{system(WindowsId, u"Windows"_s)}, {})
                                 << u"starts with UEFI"_s;
        QTest::newRow("not paired") << NotPaired << systemsAnswer({}) << u"First pair"_s;
        QTest::newRow("not connected") << homeAssistant(u"connecting"_s) << systemsAnswer({}) << u"aren't known until"_s;
        QTest::newRow("old integration") << connected << systemsAnswer({}) << u"too old"_s;
        QTest::newRow("one system") << connected << systemsAnswer(QJsonArray()) << u"Add another system"_s;
    }

    void noSystemsToChooseFor()
    {
        QFETCH(const QJsonObject, status);
        QFETCH(const QByteArray, answer);
        QFETCH(const QString, text);
        m_daemon->setStatus(status);
        m_daemon->responses[u"GET /v1/settings"_s].body = settingsWith({{WindowsId, u"e0"_s}});
        m_daemon->responses[u"GET /v1/systems"_s] = {200, answer};
        Fixture app;
        app.window.present();
        const auto *tabs = app.window.findChild<QTabWidget *>();
        QTRY_VERIFY(tabs->isTabVisible(2));
        openTab(&app.window, u"Other systems"_s);
        QVERIFY(shows(&app.window, text));
        QVERIFY(app.window.findChildren<QComboBox *>().isEmpty());
        QVERIFY(!button(&app.window, u"Save"_s)->isEnabled());

        // The systems are known once the computer is connected.
        m_daemon->responses[u"GET /v1/systems"_s].body = systemsAnswer(QJsonArray{system(WindowsId, u"Windows"_s)});
        m_daemon->setStatus(homeAssistant(u"connecting"_s, Url, u"cannot_connect"_s));
        m_daemon->setStatus(homeAssistant(u"connected"_s));
        QTRY_COMPARE(app.window.findChildren<QComboBox *>().size(), 1);
        QTRY_VERIFY(shows(&app.window, u"boot menu of the mainboard"_s));
    }

    void oldServiceHasNoSystemsTab()
    {
        m_daemon->responses[u"GET /v1/settings"_s].body = settingsWith({}); // and 404 for the systems
        Fixture app;
        app.window.present();
        QTRY_VERIFY(journal.contains(u"GET /v1/systems"));
        QTest::qWait(50);
        const auto *tabs = app.window.findChild<QTabWidget *>();
        QVERIFY(!tabs->isTabVisible(2));
        for (const int expected : {1, 3, 0}) {
            QTest::keyClick(&app.window, Qt::Key_Tab, Qt::ControlModifier);
            QCOMPARE(tabs->currentIndex(), expected);
        }
        QVERIFY(!shows(&app.window, u"error"_s));
    }

    void manySystemsWithLongNames()
    {
        QJsonArray systems;
        QJsonArray entries;
        for (int i = 0; i < 14; ++i) {
            const QString number = u"%1"_s.arg(i, 4, 16, QChar(u'0'));
            systems << system(number.repeated(16), QString(98, u'W') + number.last(2));
            entries << entry(number, number, QString(100, u'W'));
        }
        m_daemon->responses[u"GET /v1/settings"_s].body = settingsWith({});
        m_daemon->responses[u"GET /v1/systems"_s] = {200, systemsAnswer(systems, entries)};
        Fixture app;
        app.window.present();
        const auto lists = [&app] { return app.window.findChildren<QComboBox *>(); };
        QTRY_COMPARE(lists().size(), 14);
        const int height = app.window.height();
        openTab(&app.window, u"Other systems"_s);
        QTest::qWait(100);
        QCOMPARE(app.window.height(), height);
        QVERIFY2(app.window.minimumWidth() <= 600, qPrintable(QString::number(app.window.minimumWidth())));
        app.window.resize(1, app.window.height());
        QTest::qWait(100);
        const QWidget *viewport = nullptr;
        const auto scrolls = app.window.findChildren<QScrollArea *>();
        for (const QScrollArea *scroll : scrolls) {
            if (scroll->isVisible())
                viewport = scroll->viewport();
        }
        const QComboBox *last = lists().last();
        QVERIFY(last->mapTo(viewport, last->rect().topRight()).x() < viewport->width());

        // The wheel scrolls and chooses nothing, the keyboard reaches the last one.
        QWheelEvent wheel({5, 5}, last->mapToGlobal(QPointF(5, 5)), {}, {0, -120}, Qt::NoButton, Qt::NoModifier,
                          Qt::NoScrollPhase, false);
        QApplication::sendEvent(lists().last(), &wheel);
        QCOMPARE(last->currentIndex(), 0);
        auto *bar = app.window.findChild<QTabWidget *>()->tabBar();
        bar->setFocus();
        QTest::keyClick(bar, Qt::Key_Tab);
        QVERIFY(lists().first()->hasFocus());
        lists()[12]->setFocus();
        QTest::keyClick(lists()[12], Qt::Key_Tab);
        QVERIFY(last->hasFocus());
        QVERIFY(viewport->rect().intersects(QRect(last->mapTo(viewport, QPoint()), last->size())));
    }

    void smallestWindowShowsWholeTabs()
    {
        Fixture app;
        app.window.present();
        QTRY_VERIFY(app.window.findChild<QSpinBox *>()->isEnabled());
        const auto hidden = [&app] { // what scrolls out of the visible tab
            const auto scrolls = app.window.findChildren<QScrollArea *>();
            const auto current = std::find_if(scrolls.begin(), scrolls.end(), [](auto *scroll) { return scroll->isVisible(); });
            return (*current)->verticalScrollBar()->maximum();
        };
        app.window.resize(1, 1);
        QTest::qWait(100);
        if (app.window.frameGeometry().height() >= app.window.screen()->availableGeometry().height())
            QSKIP("The screen is too small");
        const int smallest = app.window.height();
        for (const int tab : {0, 1, 3}) {
            app.window.findChild<QTabWidget *>()->setCurrentIndex(tab);
            QTest::qWait(50);
            QCOMPARE(app.window.height(), smallest);
            QCOMPARE(hidden(), 0);
        }

        // It also knows about a text that got longer in another tab.
        const QJsonObject network = m_daemon->status[u"network"].toObject();
        QJsonObject longNetwork = network;
        longNetwork[u"interface"_s] = u"interface "_s.repeated(40);
        app.window.findChild<QTabWidget *>()->setCurrentIndex(0);
        m_daemon->setStatus({{u"network"_s, longNetwork}});
        QTRY_VERIFY(app.window.height() > smallest);
        const int withLongText = app.window.height();
        app.window.findChild<QTabWidget *>()->setCurrentIndex(1);
        QTest::qWait(50);
        QCOMPARE(app.window.height(), withLongText);
        QCOMPARE(hidden(), 0);
        m_daemon->setStatus({{u"network"_s, network}});
        QTRY_COMPARE(app.window.minimumHeight(), smallest);
        app.window.resize(1, 1);

        // The minimum follows the text, the size stays.
        m_daemon->setStatus({{u"restart_into_error"_s, QJsonObject{{u"system"_s, u"Windows"_s}, {u"code"_s, u"internal"_s},
                                                                   {u"message"_s, u"Log"_s}}}});
        QTRY_VERIFY(app.window.height() > smallest);
        QCOMPARE(hidden(), 0);
        const int withError = app.window.height();
        m_daemon->setStatus({{u"restart_into_error"_s, QJsonValue::Null}});
        QTRY_COMPARE(app.window.minimumHeight(), smallest);
        QCOMPARE(app.window.height(), withError);

        app.window.findChild<QTabWidget *>()->setCurrentIndex(0);
        button(&app.window, u"Pair again…"_s)->click();
        QDialog *dialog = pairingDialog(app.window);
        dialog->resize(1, 1);
        QTest::qWait(50);
        QCOMPARE(dialog->height(), dialog->layout()->totalHeightForWidth(dialog->width()));
    }

    void restartIntoAnotherSystem()
    {
        const QDateTime now = QDateTime::fromString(u"2026-12-22T20:15:20Z"_s, Qt::ISODate);
        QVERIFY(Texts::countdown(now.addSecs(12), now, true, u"%2 %3"_s).startsWith(u"Restarting into %2 %3. At "));
        QCOMPARE(Texts::shortName(u"Windows"_s), u"Windows"_s);
        QCOMPARE(Texts::shortName(QString(100, u'W')), QString(39, u'W') + u'…');
        QCOMPARE(Texts::shortName(u"<b>"_s), u"<\u2060b>"_s);

        QJsonObject restart = pending(60, u"reboot"_s);
        const QString at = restart[u"shutdown"][u"at"].toString();
        restart[u"shutdown"_s] =
            QJsonObject{{u"at"_s, at}, {u"type"_s, u"reboot"_s}, {u"system"_s, u"Windows"_s}};
        m_daemon->setStatus(restart);
        Fixture app;
        app.window.present();
        QTRY_VERIFY(shows(&app.window, u"Restarting into Windows. At "_s));

        const QJsonObject error{{u"system"_s, u"Windows"_s}, {u"code"_s, u"boot_next_failed"_s}, {u"message"_s, u"Log"_s}};
        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}, {u"restart_into_error"_s, error}});
        QTRY_VERIFY(shows(&app.window, u"The computer didn't restart into Windows. The firmware"_s));
        app.window.close();
        app.window.present();
        QVERIFY(shows(&app.window, u"The computer didn't restart into Windows."_s));
        m_daemon->setStatus({{u"restart_into_error"_s, QJsonValue::Null}});
        QTRY_VERIFY(!shows(&app.window, u"didn't restart"_s));
    }

    void restartErrors_data()
    {
        QTest::addColumn<QString>("text");
        QTest::newRow("no_boot_entry") << u"Other systems tab"_s;
        QTest::newRow("boot_next_failed") << u"boot menu"_s;
        QTest::newRow("blocked") << u"Another program"_s;
        QTest::newRow("internal") << u"asleep"_s;
        QTest::newRow("brand_new") << u"For the log"_s;
    }

    void restartErrors()
    {
        QFETCH(const QString, text);
        const QString code = QString::fromLatin1(QTest::currentDataTag());
        const QString message = Texts::restartError({{u"code"_s, code}, {u"message"_s, u"For the log"_s}});
        QVERIFY2(message.contains(text), qPrintable(message));
    }

    void replacedByAnotherSystem()
    {
        QJsonObject error{{u"code"_s, u"replaced"_s}, {u"message"_s, u"For the log"_s}};
        QVERIFY(Texts::connectionError(error).contains(u"disk was cloned"));
        error[u"system"_s] = u"Windows"_s;
        QVERIFY(Texts::connectionError(error).contains(u"at the same time: Windows ("));
        error[u"system"_s] = QString();
        QVERIFY(Texts::connectionError(error).contains(u"in a virtual machine. They"));
    }

    void aboutTab()
    {
        const auto setVersion = [this](const QString &version) { m_daemon->setStatus({{u"version"_s, version}}); };
        setVersion(QStringLiteral(APP_VERSION));
        Fixture app;
        app.window.present();
        QTRY_VERIFY(app.client.isConnected());
        openTab(&app.window, u"About"_s);
        const QString own = u"Version "_s + QStringLiteral(APP_VERSION);
        QLabel *version = nullptr;
        QLabel *author = nullptr;
        const auto labels = app.window.findChildren<QLabel *>();
        for (QLabel *label : labels) {
            if (label->text() == own)
                version = label;
            else if (label->text().contains(u"Created by"))
                author = label;
        }
        QVERIFY(version);
        QVERIFY(author);

        // The keyboard selects the version, then the link and opens it, then comes to the buttons.
        auto *bar = app.window.findChild<QTabWidget *>()->tabBar();
        bar->setFocus();
        QTest::keyClick(bar, Qt::Key_Tab);
        QVERIFY(version->hasFocus());
        QCOMPARE(version->selectedText(), own);
        m_daemon->setStatus(pending(60));
        QTRY_VERIFY(app.client.shutdownAt().isValid());
        QCOMPARE(version->selectedText(), own);
        QTest::keyClick(version, Qt::Key_Tab);
        QVERIFY(author->hasFocus());
        QVERIFY(!version->hasSelectedText());
        QEvent themeChange(QEvent::PaletteChange);
        QApplication::sendEvent(author, &themeChange);
        QCOMPARE(author->selectedText(), u"Marcin Macierzanka"_s);
        UrlCatcher browser;
        QTest::keyClick(author, Qt::Key_Return);
        QCOMPARE(browser.opened, QUrl(u"https://github.com/mmacierzanka"_s));
        const QList<std::pair<QString, QString>> pages{
            {u"GitHub"_s, u"https://github.com/mmacierzanka/ha-computer-link"_s},
            {u"GitHub (integration)"_s, u"https://github.com/mmacierzanka/ha-computer-link-integration"_s}};
        for (const auto &[text, address] : pages) {
            QTest::keyClick(app.window.focusWidget(), Qt::Key_Tab);
            QAbstractButton *link = button(&app.window, text);
            QVERIFY(link->hasFocus());
            QCOMPARE(link->toolTip(), address);
            QTest::keyClick(link, Qt::Key_Space);
            QCOMPARE(browser.opened, QUrl(address));

            // The icon is black or white like the text.
            const auto ink = [link] { return link->icon().pixmap(64).toImage().pixelColor(32, 6).lightness(); };
            for (const QColor color : {QColor(Qt::white), QColor(Qt::black)}) {
                QPalette palette;
                palette.setColor(QPalette::ButtonText, color);
                link->setPalette(palette);
                QCOMPARE(ink(), color.lightness());
            }
        }
        QTest::keyClick(app.window.focusWidget(), Qt::Key_Tab);
        QVERIFY(button(&app.window, u"Close"_s)->hasFocus());
        QTest::keyClick(app.window.focusWidget(), Qt::Key_Backtab, Qt::ShiftModifier);
        QVERIFY(button(&app.window, u"GitHub (integration)"_s)->hasFocus());

        setVersion(u"0.0.1"_s);
        QTRY_COMPARE(version->text(), own + u"\nVersion of the service: 0.0.1"_s);
        m_daemon.reset();
        QTRY_COMPARE(version->text(), own);
    }

    void unencryptedAddress()
    {
        m_daemon->setStatus(homeAssistant(u"connected"_s, u"http://homeassistant.local:8123"_s));
        Fixture app;
        app.window.present();
        QTRY_VERIFY(shows(&app.window, u"isn't encrypted"_s));
        screenshot(&app.window, u"connected-http"_s);

        // Both windows announce it each time they open, once they are on the screen.
        const auto announced = [] {
            return std::count_if(m_announced.cbegin(), m_announced.cend(),
                                 [](const QString &text) { return text.contains(u"isn't encrypted"); });
        };
        app.window.close();
        QAccessible::setActive(true);
        const auto previous = QAccessible::installUpdateHandler([](QAccessibleEvent *event) {
            const auto *widget = qobject_cast<QWidget *>(event->object());
            if (event->type() == QAccessible::Announcement && widget->window()->windowHandle()->isVisible())
                m_announced << static_cast<QAccessibleAnnouncementEvent *>(event)->message();
        });
        app.window.present();
        QTRY_COMPARE(announced(), 1);
        button(&app.window, u"Pair again…"_s)->click();
        QTRY_COMPARE(announced(), 2);
        QVERIFY(shows(pairingDialog(app.window), u"Reconfigure > Pair again"_s));
        pairingDialog(app.window)->close();
        QAccessible::installUpdateHandler(previous);
        QAccessible::setActive(false);
        m_daemon->setStatus(homeAssistant(u"connected"_s));
        QTRY_VERIFY(!shows(&app.window, u"isn't encrypted"_s));
    }

    // Text from the server is shown as it is and doesn't widen the window.
    void hostileTexts()
    {
        const QString message = u"<b>bold</b> <img src=x>"_s + QString(170, u'W');
        const QString url = u"http://"_s + QString(60, u'w') + u".example.com/"_s + QString(200, u'w');
        m_daemon->setStatus(homeAssistant(u"connecting"_s, url, u"brand_new"_s, message));
        Fixture app;
        app.window.present();
        QTRY_VERIFY(shows(&app.window, u"<b>bold</b>"_s));
        QTest::qWait(100);
        QVERIFY2(app.window.minimumWidth() <= 600, qPrintable(QString::number(app.window.minimumWidth())));
        const auto labels = app.window.findChildren<QLabel *>();
        for (const QLabel *label : labels) {
            if (label->text().contains(u"<b>"))
                QCOMPARE(label->textFormat(), Qt::PlainText);
        }
        screenshot(&app.window, u"long-texts"_s);

        button(&app.window, u"Pair again…"_s)->click();
        QDialog *dialog = pairingDialog(app.window);
        m_daemon->responses[u"POST /v1/pairing"_s] = {
            502, QJsonDocument(QJsonObject{{u"error"_s, QJsonObject{{u"code"_s, u"brand_new"_s},
                                                                    {u"message"_s, message}}}}).toJson()};
        submitPairing(app.window, url, u"12345678"_s);
        QTRY_VERIFY(shows(dialog, u"<b>bold</b>"_s));
        QTest::qWait(100);
        QVERIFY(dialog->width() <= 600);
        QVERIFY(dialog->height() >= dialog->layout()->totalHeightForWidth(dialog->width()));
        screenshot(dialog, u"pairing-long-texts"_s);
    }

    void restartIntoClientAndSettingsSignal()
    {
        m_daemon->status[u"os"_s] = u"Debian GNU/Linux"_s;
        m_daemon->responses[u"POST /v1/restart-into"_s] = {204, {}};
        m_daemon->responses[u"PATCH /v1/settings"_s] = {200, settingsWith({{WindowsId, u"e0"_s}})};

        AgentClient client(socketPath());
        QSignalSpy settingsSpy(&client, &AgentClient::settingsChanged);
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        QCOMPARE(client.operatingSystem(), u"Debian GNU/Linux"_s);

        AgentClient::Reply restartReply{-1, {}};
        client.restartInto(WindowsId, [&](const AgentClient::Reply &reply) { restartReply = reply; });
        QTRY_COMPARE(restartReply.status, 204);
        QCOMPARE(journal.last(), u"POST /v1/restart-into {\"agent_id\":\"%1\"}"_s.arg(WindowsId));

        AgentClient::Reply patchReply{-1, {}};
        client.changeSettings({{u"boot_entries"_s, QJsonObject{{WindowsId, u"e0"_s}}}},
                              [&](const AgentClient::Reply &reply) { patchReply = reply; });
        QTRY_COMPARE(patchReply.status, 200);
        QCOMPARE(settingsSpy.count(), 1);
        QCOMPARE(settingsSpy.first().first().toJsonObject()[u"boot_entries"][WindowsId].toString(), u"e0"_s);

        m_daemon->responses[u"PATCH /v1/settings"_s] = {422, apiError("invalid_boot_entry")};
        patchReply = {-1, {}};
        client.changeSettings({{u"boot_entries"_s, QJsonObject{}}},
                              [&](const AgentClient::Reply &reply) { patchReply = reply; });
        QTRY_COMPARE(patchReply.status, 422);
        QCOMPARE(settingsSpy.count(), 1);

        QVERIFY(Texts::restartNotAuthorized().contains(u"permission"));
        const auto cleanup = qScopeGuard([] { qDeleteAll(qApp->findChildren<QTranslator *>()); });
        installTranslations({u"pl-PL"_s});
        QVERIFY(Texts::restartNotAuthorized().contains(u"uprawnień"));
    }

private:
    void sendChunk(const QByteArray &data)
    {
        m_daemon->sendRaw(data);
        QTest::qWait(1);
    }

    std::unique_ptr<FakeDaemon> m_daemon;
    inline static QStringList m_announced; // to screen readers
};

int main(int argc, char *argv[])
{
    qputenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent");
    qputenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path=/nonexistent");
    qputenv("LC_ALL", "C.UTF-8");
    qputenv("TZ", "UTC");
    qputenv("QT_QPA_PLATFORM", "offscreen");
    QApplication app(argc, argv);
    QApplication::setQuitOnLastWindowClosed(false);
    TestShared test;
    return QTest::qExec(&test, argc, argv);
}

#include "test_shared.moc"
