#include "agentclient.h"
#include "fakes.h"
#include "linux/notificationtext.h"
#include "notifications.h"
#include "pairingdialog.h"
#include "settingswindow.h"
#include "texts.h"
#include "tray.h"

#include <KStatusNotifierItem>

#include <QAbstractButton>
#include <QAccessible>
#include <QApplication>
#include <QCheckBox>
#include <QClipboard>
#include <QDesktopServices>
#include <QDir>
#include <QJsonArray>
#include <QLabel>
#include <QLayout>
#include <QLineEdit>
#include <QMenu>
#include <QMessageBox>
#include <QProcess>
#include <QPushButton>
#include <QRegularExpression>
#include <QScrollArea>
#include <QSignalSpy>
#include <QSpinBox>
#include <QSystemTrayIcon>
#include <QTabBar>
#include <QTabWidget>
#include <QTemporaryDir>
#include <QTest>
#include <QTextDocument>
#include <QWindow>

using namespace std::chrono_literals;

namespace
{
const QByteArray Settings = R"({"shutdown_delay_seconds":15,"allow_unlock":false})";
const QString Url = u"https://ha.example.com"_s;
const QStringList Schemes{u"http"_s, u"https"_s, u"file"_s, u"javascript"_s};

QAbstractButton *button(const QWidget *window, const QString &text)
{
    const auto buttons = window->findChildren<QAbstractButton *>();
    for (QAbstractButton *candidate : buttons) {
        if (candidate->isVisible() && candidate->text().remove(u'&') == text)
            return candidate;
    }
    return nullptr;
}

bool shows(const QWidget *window, const QString &text)
{
    const auto labels = window->findChildren<QLabel *>();
    return std::any_of(labels.begin(), labels.end(),
                       [&text](const QLabel *label) { return label->isVisible() && label->text().contains(text); });
}

QString currentTab(const QWidget *window)
{
    const auto *tabs = window->findChild<QTabWidget *>();
    static const QRegularExpression mnemonic(u"&(?!&)"_s); // keeps one of "&&"
    return tabs->tabText(tabs->currentIndex()).remove(mnemonic);
}

void openTab(const QWidget *window, const QString &name)
{
    if (currentTab(window) != name)
        window->findChild<QTabWidget *>()->setCurrentIndex(name == u"General" ? 0 : 1);
    QCOMPARE(currentTab(window), name);
}

QJsonObject pending(int seconds, const QString &type = u"poweroff"_s)
{
    const QString at = QDateTime::currentDateTimeUtc().addSecs(seconds).toString(Qt::ISODate);
    return {{u"shutdown"_s, QJsonObject{{u"at"_s, at}, {u"type"_s, type}}}};
}

// The `home_assistant` field of the status.
QJsonObject homeAssistant(const QString &state, const QString &url = Url, const QString &error = {},
                          const QString &message = u"For the log"_s)
{
    const QJsonValue problem =
        error.isEmpty() ? QJsonValue() : QJsonObject{{u"code"_s, error}, {u"message"_s, message}};
    return {{u"home_assistant"_s, QJsonObject{{u"state"_s, state},
                                              {u"since"_s, u"2026-12-22T18:00:00Z"_s},
                                              {u"url"_s, url},
                                              {u"page_url"_s, url},
                                              {u"error"_s, problem}}}};
}

const QJsonObject NotPaired{{u"home_assistant"_s, QJsonObject{{u"state"_s, u"not_paired"_s},
                                                             {u"since"_s, QJsonValue::Null},
                                                             {u"url"_s, QJsonValue::Null},
                                                             {u"page_url"_s, QJsonValue::Null},
                                                             {u"error"_s, QJsonValue::Null}}}};

QByteArray apiError(const QByteArray &code)
{
    return R"({"error":{"code":")" + code + R"(","message":"For the log"}})";
}

// What Home Assistant sends to show a notification.
QJsonObject message(const QString &id, const QJsonArray &buttons = {}, const QJsonValue &link = {})
{
    return {{u"id"_s, id}, {u"title"_s, u"Front door"_s}, {u"message"_s, u"Someone is there"_s}, {u"link"_s, link},
            {u"buttons"_s, buttons}};
}

QJsonObject answerButton(const QString &action, const QString &title, const QJsonValue &link = {})
{
    return {{u"action"_s, action}, {u"title"_s, title}, {u"link"_s, link}};
}

// The field with this label.
QLineEdit *field(const QWidget *window, const QString &label)
{
    const auto labels = window->findChildren<QLabel *>();
    for (const QLabel *candidate : labels) {
        if (candidate->text().remove(u'&') == label)
            return qobject_cast<QLineEdit *>(candidate->buddy());
    }
    return nullptr;
}

// Set SCREENSHOT_DIR to keep pictures of the main states.
void screenshot(QWidget *window, const QString &name)
{
    const QString directory = qEnvironmentVariable("SCREENSHOT_DIR");
    if (!directory.isEmpty()) {
        QTest::qWait(100); // let the layout settle
        QVERIFY(window->grab().save(directory + u'/' + name + u".png"_s));
    }
}
}

class TestGui : public QObject
{
    Q_OBJECT

public:
    Q_INVOKABLE void openUrl(const QUrl &url)
    {
        m_opened << url.toString();
        m_token = qgetenv("XDG_ACTIVATION_TOKEN");
    }

private Q_SLOTS:
    void initTestCase()
    {
        m_bus = QDBusConnection::connectToBus(qEnvironmentVariable("DBUS_SESSION_BUS_ADDRESS"), u"fakes"_s);
        QVERIFY(m_bus.isConnected());
        m_notifications = std::make_unique<FakeNotifications>(m_bus);
        m_systemd = std::make_unique<FakeSystemd>(m_bus);
    }

    void init()
    {
        while (const QMessageBox *left = messageBox()) // by a test that failed
            delete left;
        m_daemon.reset(); // removes its socket, so it has to go first
        m_daemon = std::make_unique<FakeDaemon>(socketPath());
        m_daemon->responses = {{u"GET /v1/settings"_s, {200, Settings}}, {u"DELETE /v1/shutdown"_s, {204, {}}}};
        m_systemd->setUnit(u"active"_s, u"enabled"_s);
        m_systemd->refuse.clear();
        m_systemd->hold = false;
        m_notifications->visible.clear();
        m_notifications->shown = 0;
        m_notifications->updated = 0;
        m_notifications->hold = false;
        m_notifications->forgetRefusals();
        m_opened.clear();
        for (const QString &scheme : Schemes)
            QDesktopServices::setUrlHandler(scheme, this, "openUrl");
        qunsetenv("XDG_CURRENT_DESKTOP");
        journal.clear();
    }

    void cleanupTestCase()
    {
        m_daemon.reset();
        m_systemd.reset();
        m_notifications.reset();
    }

    // Event stream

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

    // Tray and notification

    void notificationFollowsTheShutdown()
    {
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        QCOMPARE(m_notifications->shown, 0U);

        m_daemon->setStatus(pending(60));
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        const auto notification = m_notifications->visible.first();
        QCOMPARE(notification.hints[u"urgency"_s].toInt(), 2);
        QVERIFY(notification.text.contains(Texts::shutdownTime(client.shutdownAt())));

        // Neither other changes nor a reconnect show it again.
        m_daemon->setStatus({{u"hostname"_s, u"other-pc"_s}});
        m_daemon->drop();
        QTRY_VERIFY(!client.isConnected());
        QCOMPARE(m_notifications->visible.size(), 1);
        QTRY_VERIFY(client.isConnected());
        QTest::qWait(100);
        QCOMPARE(m_notifications->shown, 1U);

        // An earlier time replaces it.
        m_daemon->setStatus(pending(30));
        QTRY_COMPARE(m_notifications->shown, 2U);
        QTRY_COMPARE(m_notifications->visible.size(), 1);

        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_VERIFY(m_notifications->visible.isEmpty());
    }

    void notificationDisappearsAfterCancelWhileDisconnected()
    {
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        m_daemon->setStatus(pending(60));
        client.connectToAgent();
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        m_daemon->drop();
        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_VERIFY(m_notifications->visible.isEmpty());
    }

    void lostShutdownExpires()
    {
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        m_daemon->setStatus(pending(3));
        client.connectToAgent();
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        m_daemon->stop();
        QTRY_VERIFY(!client.isConnected());
        QVERIFY(client.shutdownAt().isValid());
        QCOMPARE(m_notifications->visible.size(), 1);
        QTRY_VERIFY(m_notifications->visible.isEmpty());
        QVERIFY(!client.shutdownAt().isValid());
    }

    void notificationCancels()
    {
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        m_daemon->setStatus(pending(60));
        client.connectToAgent();
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        m_notifications->click(m_notifications->visible.firstKey(), u"Cancel"_s);
        QTRY_VERIFY(journal.contains(u"DELETE /v1/shutdown"));
        QTest::qWait(100);
        QVERIFY(m_notifications->visible.isEmpty());
    }

    void notificationTellsTheDelay_data()
    {
        QTest::addColumn<int>("phase"); // milliseconds since the last whole second
        QTest::addColumn<int>("seconds");
        QTest::addColumn<int>("setting");
        QTest::addColumn<QString>("text");
        // The daemon rounds up, so between 60 and 61 seconds are left, less the time until the tray knows.
        QTest::newRow("from Home Assistant") << 10 << 61 << 60 << u", in 60 s"_s;
        QTest::newRow("from Home Assistant, later in the second") << 900 << 61 << 60 << u", in 60 s"_s;
        QTest::newRow("from Home Assistant, late") << 100 << 60 << 60 << u", in 60 s"_s;
        QTest::newRow("another delay") << 100 << 300 << 60 << u", in 300 s"_s;
        QTest::newRow("no settings") << 100 << 30 << 0 << u", in 30 s"_s;
        QTest::newRow("long") << 100 << 3600 << 60 << u", in 60 min"_s;
        QTest::newRow("just passed") << 700 << 0 << 60 << u", in 0 s"_s;
    }

    void notificationTellsTheDelay()
    {
        QFETCH(const int, phase);
        QFETCH(const int, seconds);
        QFETCH(const int, setting);
        QFETCH(const QString, text);
        if (setting)
            m_daemon->responses[u"GET /v1/settings"_s] = {
                200, "{\"shutdown_delay_seconds\":" + QByteArray::number(setting) + "}"};
        else
            m_daemon->responses.remove(u"GET /v1/settings"_s);
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        QTest::qWait((1000 + phase - QTime::currentTime().msec()) % 1000);
        m_daemon->setStatus(pending(seconds));
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        const QString shown = m_notifications->visible.first().text;
        QVERIFY2(shown.endsWith(text), qPrintable(shown));

        // Only another time changes it.
        QTest::qWait(2050 - QTime::currentTime().msec());
        QCOMPARE(m_notifications->shown, 1U);
        QCOMPARE(m_notifications->updated, 0U);
        m_daemon->setStatus(pending(20));
        QTRY_COMPARE(m_notifications->shown, 2U);
        QVERIFY(m_notifications->visible.first().text.endsWith(u", in 20 s"));
    }

    void notificationDoesNotWaitForSettings()
    {
        m_daemon->responses[u"GET /v1/settings"_s] = {0, {}};
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());

        // Cancelled and ordered again for the same time, before the settings are known.
        const QJsonObject shutdown = pending(30);
        const QJsonObject none{{u"shutdown"_s, QJsonValue::Null}};
        for (const QJsonObject &status : {shutdown, none, shutdown}) {
            m_daemon->setStatus(status);
            QTRY_COMPARE(client.shutdownAt().isValid(), status == shutdown);
        }
        QTRY_COMPARE_WITH_TIMEOUT(m_notifications->shown, 1U, 2s);
        QTest::qWait(300);
        QCOMPARE(m_notifications->shown, 1U);
        m_daemon->setStatus(none);
        QTRY_VERIFY(m_notifications->visible.isEmpty());
    }

    void notificationCountsDownInPlasma()
    {
        qputenv("XDG_CURRENT_DESKTOP", "test:KDE");
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        const auto ends = [this](const QString &text) {
            return m_notifications->visible.size() == 1 && m_notifications->visible.first().text.endsWith(text);
        };
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        QTest::qWait(1000 - QTime::currentTime().msec()); // the daemon gives whole seconds
        m_daemon->setStatus(pending(16));
        QTRY_VERIFY(ends(u", in 15 s"_s));
        QTRY_VERIFY(ends(u", in 14 s"_s));
        QTRY_VERIFY(ends(u", in 13 s"_s));
        QCOMPARE(m_notifications->shown, 1U);

        // Without the service nobody knows whether it still counts down.
        m_daemon->drop();
        QTRY_VERIFY(ends(Texts::shutdownTime(client.shutdownAt())));
        QTRY_VERIFY(ends(u" s"_s));
        QCOMPARE(m_notifications->shown, 1U);

        // Another time counts down from the start. An unchanged text isn't sent again.
        m_daemon->setStatus(pending(3600));
        QTRY_VERIFY(ends(u", in 60 min"_s));
        const uint updated = m_notifications->updated;
        QTest::qWait(1500);
        QCOMPARE(m_notifications->updated, updated);
        QCOMPARE(m_notifications->shown, 2U);

        // Once closed by the user, it stays closed.
        m_daemon->setStatus(pending(30));
        QTRY_COMPARE(m_notifications->shown, 3U);
        QTRY_VERIFY(m_notifications->updated > updated);
        m_notifications->close(m_notifications->visible.firstKey(), 2);
        QTest::qWait(2200);
        QVERIFY(m_notifications->visible.isEmpty());
        QCOMPARE(m_notifications->shown, 3U);

        // The service is lost before the notification appears.
        m_daemon->responses[u"GET /v1/settings"_s] = {0, {}};
        m_daemon->setStatus(pending(60));
        QTRY_VERIFY(m_notifications->visible.isEmpty());
        m_daemon->stop();
        QTRY_COMPARE(m_notifications->shown, 4U);
        QTRY_VERIFY(ends(Texts::shutdownTime(client.shutdownAt())));
    }

    void notificationSurvivesRestartOfTheService()
    {
        qputenv("XDG_CURRENT_DESKTOP", "test:KDE");
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        m_daemon->setStatus(pending(3600));
        QTRY_COMPARE(m_notifications->visible.size(), 1);

        // Back so soon that only the text from before is sent again.
        m_daemon->drop();
        QTRY_VERIFY(!client.isConnected());
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        QTest::qWait(300);
        QCOMPARE(m_notifications->refused, 0U);
        QCOMPARE(m_notifications->shown, 1U);
        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_VERIFY(m_notifications->visible.isEmpty());
    }

    void failedCancelIsReported()
    {
        m_daemon->responses[u"DELETE /v1/shutdown"_s] = {500, apiError("internal")};
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        m_daemon->setStatus(pending(60));
        client.connectToAgent();
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        m_notifications->click(m_notifications->visible.firstKey(), u"Cancel"_s);
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        QVERIFY(m_notifications->visible.first().text.contains(u"shutdown -c"));
        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_VERIFY(m_notifications->visible.isEmpty());
    }

    void countdownFollowsTheType_data()
    {
        QTest::addColumn<QString>("desktop");
        QTest::newRow("Plasma") << u"KDE"_s;
        QTest::newRow("another desktop") << u"XFCE"_s;
    }

    void countdownFollowsTheType()
    {
        QFETCH(const QString, desktop);
        qputenv("XDG_CURRENT_DESKTOP", desktop.toUtf8());
        m_daemon->responses[u"DELETE /v1/shutdown"_s] = {500, apiError("internal")};
        Fixture app;
        const Tray tray(&app.client, &app.service);
        const auto *plasmaIcon = tray.findChild<KStatusNotifierItem *>();
        const auto *icon = tray.findChild<QSystemTrayIcon *>();
        const auto toolTip = [&] { return plasmaIcon ? plasmaIcon->toolTipTitle() : icon->toolTip(); };
        const QAction *cancel = (plasmaIcon ? plasmaIcon->contextMenu() : icon->contextMenu())->actions().first();
        QTRY_VERIFY(app.client.isConnected());
        QCOMPARE(cancel->text(), u"&Cancel shutdown"_s);

        const auto title = [this] {
            return m_notifications->visible.size() == 1 ? m_notifications->visible.first().title : QString();
        };
        // The same time each time, so that only the type changes.
        QJsonObject status = pending(300, u"reboot"_s);
        const QString at = status[u"shutdown"][u"at"].toString();
        const auto turnInto = [this, &at](const QJsonValue &type) {
            m_daemon->setStatus({{u"shutdown"_s, QJsonObject{{u"at"_s, at}, {u"type"_s, type}}}});
        };
        m_daemon->setStatus(status);
        app.window.present();
        openTab(&app.window, u"Power & Lock"_s);
        for (const bool restart : {true, false, true}) {
            const QString noun = restart ? u"restart"_s : u"shutdown"_s;
            const QString verb = restart ? u"restart"_s : u"shut down"_s;
            const QString doing = restart ? u"Restarting. At "_s : u"Shutting down. At "_s;
            if (!restart)
                turnInto(u"halt"_s); // unknown types mean a shutdown
            else if (m_notifications->shown)
                turnInto(u"reboot"_s);
            QTRY_COMPARE(cancel->text(), u"&Cancel "_s + noun);
            QVERIFY(toolTip().contains(doing));
            QTRY_VERIFY(shows(&app.window, doing));
            QTRY_COMPARE(title(), u"This computer is about to "_s + verb);
            QVERIFY(m_notifications->visible.first().text.startsWith(restart ? u"Restart at "_s : u"Shutdown at "_s));

            button(&app.window, u"Cancel "_s + noun)->click();
            QTRY_VERIFY(shows(&app.window, u"The %1 couldn't be cancelled"_s.arg(noun)));
            m_notifications->click(m_notifications->visible.firstKey(), u"Cancel"_s);
            QTRY_COMPARE(title(), u"Couldn't cancel the "_s + noun);
            QVERIFY(m_notifications->visible.first().text.startsWith(u"The %1 couldn't"_s.arg(noun)));
        }
        turnInto(u"poweroff"_s);
        QTRY_VERIFY(!shows(&app.window, u"couldn't be cancelled"_s));
        QTRY_COMPARE(title(), u"This computer is about to shut down"_s);
        turnInto(u"reboot"_s);
        QTRY_COMPARE(title(), u"This computer is about to restart"_s);
        screenshot(&app.window, u"restarting"_s);
        m_daemon->drop();
        QTRY_VERIFY(!app.client.isConnected());
        QCOMPARE(cancel->text(), u"&Cancel restart"_s);
        // Only in Plasma the text changes in place: the countdown stops.
        QTRY_COMPARE(m_notifications->visible.first().text.contains(u", in "), !plasmaIcon);
        QVERIFY(m_notifications->visible.first().text.startsWith(u"Restart at "));
    }

    void trayShowsTheState()
    {
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        const auto *icon = tray.findChild<QSystemTrayIcon *>();
        const QAction *cancel = icon->contextMenu()->actions().first();
        QVERIFY(icon->toolTip().contains(u"not running"));
        QCOMPARE(icon->icon().name(), QStringLiteral(APP_ID "-offline-symbolic"));
        QVERIFY(!cancel->isEnabled());

        client.connectToAgent();
        QTRY_VERIFY(icon->toolTip().contains(u"Connected to Home Assistant"));
        QCOMPARE(icon->icon().name(), QStringLiteral(APP_ID "-symbolic"));
        QVERIFY(!cancel->isEnabled());

        // The connection to Home Assistant changes only the tooltip.
        m_daemon->setStatus(homeAssistant(u"connecting"_s, Url, u"unknown"_s, u"<b>From the server</b>"_s));
        QTRY_VERIFY(icon->toolTip().endsWith(u"Not connected to Home Assistant"));
        QCOMPARE(icon->icon().name(), QStringLiteral(APP_ID "-symbolic"));
        m_daemon->setStatus(NotPaired);
        QTRY_VERIFY(icon->toolTip().endsWith(u"Not paired with Home Assistant"));
        QCOMPARE(icon->icon().name(), QStringLiteral(APP_ID "-symbolic"));
        QCOMPARE(m_notifications->shown, 0U);

        m_daemon->setStatus(pending(60));
        QTRY_VERIFY(icon->toolTip().contains(u"Shutting down"));
        QVERIFY(cancel->isEnabled());

        m_daemon->drop();
        QTRY_VERIFY(icon->toolTip().contains(u"not running"));
        QCOMPARE(icon->icon().name(), QStringLiteral(APP_ID "-offline-symbolic"));
        QVERIFY(!cancel->isEnabled());
    }

    void trayOpensHomeAssistant_data()
    {
        QTest::addColumn<QString>("page");
        QTest::addColumn<bool>("opens");
        QTest::newRow("https") << u"https://ha.example.com/config/devices/device/0123"_s << true;
        QTest::newRow("http") << u"http://ha.example.com:8123"_s << true;
        QTest::newRow("null") << QString() << false;
        QTest::newRow("file") << u"file:///etc/passwd"_s << false;
        QTest::newRow("script") << u"javascript:alert(1)"_s << false;
        QTest::newRow("no host") << u"https:/config"_s << false;
        QTest::newRow("no scheme") << u"ha.example.com"_s << false;
    }

    void trayOpensHomeAssistant()
    {
        QFETCH(const QString, page);
        QFETCH(const bool, opens);
        QJsonObject status = m_daemon->status[u"home_assistant"].toObject();
        status[u"page_url"] = page.isEmpty() ? QJsonValue() : page;
        m_daemon->status[u"home_assistant"_s] = status;

        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        QSignalSpy settings(&tray, &Tray::settingsRequested);
        auto *icon = tray.findChild<QSystemTrayIcon *>();
        QAction *open = nullptr;
        const auto actions = icon->contextMenu()->actions();
        for (QAction *action : actions) {
            if (action->text().remove(u'&') == u"Open Home Assistant")
                open = action;
        }
        QVERIFY(open);
        QVERIFY(!open->isEnabled());
        Q_EMIT icon->activated(QSystemTrayIcon::Trigger); // the service isn't running
        QCOMPARE(settings.count(), 1);

        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        QCOMPARE(open->isEnabled(), opens);
        Q_EMIT icon->activated(QSystemTrayIcon::Trigger);
        QCOMPARE(settings.count(), opens ? 1 : 2);
        open->trigger();
        QCOMPARE(m_opened, opens ? QStringList({page, page}) : QStringList());
    }

    void trayCountsDown()
    {
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        const auto *icon = tray.findChild<QSystemTrayIcon *>();
        // Whether the ring is still there, half of the way from 12 o'clock to 3 and to 9 o'clock.
        const auto ring = [icon] {
            const QImage image = icon->icon().pixmap(64, 64).toImage();
            return std::pair(qAlpha(image.pixel(50, 13)) == 255, qAlpha(image.pixel(13, 13)) == 255);
        };
        client.connectToAgent();
        QTest::qWait(1050 - QTime::currentTime().msec()); // the daemon gives whole seconds, so 6.95 s are left
        m_daemon->setStatus(pending(7));
        QTRY_VERIFY(icon->toolTip().contains(Texts::shutdownTime(client.shutdownAt()) + u", in 6 s"_s));
        QCOMPARE(ring(), std::pair(true, true));
        QTRY_VERIFY(icon->toolTip().endsWith(u"in 5 s"));
        QCOMPARE(ring(), std::pair(true, false));

        // A reconnect goes on where it was.
        m_daemon->drop();
        QTRY_COMPARE(icon->icon().name(), QStringLiteral(APP_ID "-offline-symbolic"));
        QTRY_VERIFY(icon->icon().name().isEmpty());
        QCOMPARE(ring(), std::pair(true, false));
        QTRY_VERIFY_WITH_TIMEOUT(icon->toolTip().endsWith(u"in 0 s"), 7s);
        QCOMPARE(ring(), std::pair(false, false));

        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_COMPARE(icon->icon().name(), QStringLiteral(APP_ID "-symbolic"));
        QTest::qWait(1100);
        QCOMPARE(icon->icon().name(), QStringLiteral(APP_ID "-symbolic"));
    }

    void trayHidesInPlasmaWhileAllIsWell()
    {
        qputenv("XDG_CURRENT_DESKTOP", "KDE");
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        auto *icon = tray.findChild<KStatusNotifierItem *>();
        auto *grace = tray.findChild<QTimer *>(Qt::FindDirectChildrenOnly);
        grace->setTimerType(Qt::PreciseTimer); // a coarse one rounds the remaining time to whole seconds
        const auto waits = [icon, grace](KStatusNotifierItem::ItemStatus status, std::chrono::milliseconds time) {
            return icon->status() == status && grace->isActive() && grace->intervalAsDuration() == time;
        };
        const auto is = [icon, grace](KStatusNotifierItem::ItemStatus status) {
            return icon->status() == status && !grace->isActive();
        };
        const auto Passive = KStatusNotifierItem::Passive;
        const auto Active = KStatusNotifierItem::Active;
        QVERIFY(!tray.findChild<QSystemTrayIcon *>()->isVisible());

        // Nothing is known yet.
        QVERIFY(waits(Passive, 5s));
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        QVERIFY(is(Passive));
        QCOMPARE(icon->iconName(), QStringLiteral(APP_ID "-symbolic"));

        // Home Assistant restarts. Further news don't prolong the wait.
        m_daemon->setStatus(homeAssistant(u"connecting"_s));
        QTRY_VERIFY(waits(Passive, 60s));
        QVERIFY(icon->toolTipTitle().endsWith(u"Not connected to Home Assistant"));
        QTest::qWait(100);
        m_daemon->setStatus(homeAssistant(u"connecting"_s, Url, u"cannot_connect"_s));
        QTRY_COMPARE(client.status()[u"home_assistant"][u"error"][u"code"].toString(), u"cannot_connect");
        QVERIFY(waits(Passive, 60s));
        QVERIFY(grace->remainingTime() <= 59900);
        m_daemon->setStatus(homeAssistant(u"connected"_s));
        QTRY_VERIFY(is(Passive));

        // Home Assistant stays away.
        m_daemon->setStatus(homeAssistant(u"connecting"_s));
        QTRY_VERIFY(waits(Passive, 60s));
        grace->start(0);
        QTRY_VERIFY(is(Active));
        m_daemon->setStatus(homeAssistant(u"connected"_s));
        QTRY_VERIFY(is(Passive));

        // The service restarts, then stays away.
        m_daemon->drop();
        QTRY_VERIFY(waits(Passive, 5s));
        QVERIFY(icon->toolTipTitle().endsWith(u"Service not running"));
        QCOMPARE(icon->iconName(), QStringLiteral(APP_ID "-offline-symbolic"));
        QTRY_VERIFY(is(Passive));
        m_daemon->stop();
        QTRY_VERIFY(waits(Passive, 5s));
        grace->start(0);
        QTRY_VERIFY(is(Active));
        m_daemon->start();
        QTRY_VERIFY(is(Passive));

        // An icon that is needed doesn't disappear for the time of a restart.
        m_daemon->setStatus(NotPaired);
        QTRY_VERIFY(is(Active));
        m_daemon->drop();
        QTRY_VERIFY(waits(Active, 5s));
        QTRY_VERIFY(is(Active));
        m_daemon->setStatus(homeAssistant(u"connecting"_s));
        QTRY_VERIFY(waits(Active, 60s));
        m_daemon->setStatus(homeAssistant(u"connected"_s));
        QTRY_VERIFY(is(Passive));

        m_daemon->setStatus(pending(60));
        QTRY_VERIFY(is(Active));
        QVERIFY(icon->iconName().isEmpty() && !icon->iconPixmap().isNull());
        m_daemon->drop();
        QTRY_VERIFY(!client.isConnected());
        QVERIFY(is(Active)); // logind goes on counting down
        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_VERIFY(is(Passive));
    }

    void trayWorksInPlasma()
    {
        qputenv("XDG_CURRENT_DESKTOP", "KDE");
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        QSignalSpy settings(&tray, &Tray::settingsRequested);
        auto *icon = tray.findChild<KStatusNotifierItem *>();
        QMenu *menu = icon->contextMenu();
        Q_EMIT menu->aboutToShow();
        QStringList entries;
        const auto actions = menu->actions();
        for (const QAction *action : actions)
            entries << action->text().remove(u'&');
        QCOMPARE(entries, QStringList({u"Cancel shutdown"_s, QString(), u"Open Home Assistant"_s, u"Settings"_s,
                                       u"Quit"_s}));
        icon->activate(); // the service isn't running
        QCOMPARE(settings.count(), 1);
        actions[3]->trigger();
        QCOMPARE(settings.count(), 2);
    }

    void trayAlwaysShowsOutsidePlasma()
    {
        qputenv("XDG_CURRENT_DESKTOP", "ubuntu:GNOME");
        AgentClient client(socketPath());
        ServiceControl service(&client);
        const Tray tray(&client, &service);
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        QVERIFY(!tray.findChild<KStatusNotifierItem *>());
        QVERIFY(tray.findChild<QSystemTrayIcon *>()->isVisible());
    }

    // Notifications from Home Assistant

    void messagesComeAndGo()
    {
        AgentClient client(socketPath());
        auto notifications = std::make_unique<Notifications>(&client);
        client.connectToAgent();
        QTRY_COMPARE(m_daemon->notificationStreams(), 1);
        const auto titles = [this] {
            QStringList list;
            for (const auto &notification : std::as_const(m_notifications->visible))
                list << notification.title;
            return list;
        };

        m_daemon->sendNotification("notification", message(u"a"_s, {answerButton(u"OPEN"_s, u"Open"_s),
                                                                    answerButton(u"OPEN"_s, u"Again"_s)}));
        QTRY_COMPARE(titles(), QStringList{u"Front door"_s});
        const auto notification = m_notifications->visible.first();
        QCOMPARE(notification.text, u"Someone is there"_s);
        QCOMPARE(notification.actions,
                 QStringList({u"default"_s, u"Close"_s, u"1"_s, u"Open"_s, u"2"_s, u"Again"_s}));
        QCOMPARE(notification.hints[u"x-kde-eventId"_s].toString(), u"homeAssistant"_s);
        QVERIFY(!notification.hints.contains(u"resident"_s));
        QVERIFY(!notification.hints.contains(u"urgency"_s));

        // Several at once, one without a title, among events that are ignored.
        QJsonObject untitled = message(u"b"_s);
        untitled[u"title"] = QJsonValue::Null;
        m_daemon->sendNotification("brand_new", message(u"x"_s));
        m_daemon->sendNotification("clear", {{u"id"_s, u"unknown"_s}});
        m_daemon->sendNotification("notification", untitled);
        QTRY_COMPARE(titles(), QStringList({u"Front door"_s, u"Home Assistant"_s}));

        // A broken stream takes nothing away, and neither does a restart of the service.
        m_daemon->dropNotifications();
        QTRY_COMPARE_WITH_TIMEOUT(m_daemon->notificationStreams(), 1, 5s);
        m_daemon->drop();
        QTRY_COMPARE_WITH_TIMEOUT(m_daemon->notificationStreams(), 1, 5s);
        QCOMPARE(titles().size(), 2);

        // Replaced by Home Assistant.
        QJsonObject replacement = message(u"c"_s);
        replacement[u"title"] = u"Back door"_s;
        m_daemon->sendNotification("clear", {{u"id"_s, u"a"_s}});
        m_daemon->sendNotification("notification", replacement);
        QTRY_COMPARE(titles(), QStringList({u"Home Assistant"_s, u"Back door"_s}));

        // Closed by the user before Home Assistant removes it.
        m_notifications->close(m_notifications->visible.firstKey(), 2);
        m_daemon->sendNotification("clear", {{u"id"_s, u"b"_s}});
        QTest::qWait(100);
        QCOMPARE(titles(), QStringList{u"Back door"_s});

        m_daemon->sendNotification("notification", message(u"d"_s));
        QTRY_COMPARE(titles().size(), 2);
        QTest::qWait(100); // until the program knows that it is shown
        notifications.reset(); // the program quits
        QTRY_COMPARE(titles(), QStringList());
        QCOMPARE(m_notifications->shown, 4U);
        QCOMPARE(journal, QStringList()); // closing isn't reported
    }

    void messageHasItsUrgency_data()
    {
        QTest::addColumn<QJsonValue>("urgency");
        QTest::addColumn<QVariant>("hint");
        QTest::addColumn<int>("timeout");
        QTest::newRow("low") << QJsonValue(u"low"_s) << QVariant(0) << -1;
        QTest::newRow("normal") << QJsonValue(u"normal"_s) << QVariant() << -1;
        QTest::newRow("critical") << QJsonValue(u"critical"_s) << QVariant(2) << 0;
        QTest::newRow("older service") << QJsonValue(QJsonValue::Undefined) << QVariant() << -1;
        QTest::newRow("unknown") << QJsonValue(u"high"_s) << QVariant() << -1;
        QTest::newRow("wrong type") << QJsonValue(2) << QVariant() << -1;
    }

    void messageHasItsUrgency()
    {
        QFETCH(const QJsonValue, urgency);
        QFETCH(const QVariant, hint);
        QFETCH(const int, timeout);
        AgentClient client(socketPath());
        const Notifications notifications(&client);
        client.connectToAgent();
        QTRY_COMPARE(m_daemon->notificationStreams(), 1);

        // It replaces one with another urgency.
        QJsonObject replaced = message(u"a"_s);
        replaced[u"urgency"] = hint.toInt() == 2 ? u"low"_s : u"critical"_s;
        m_daemon->sendNotification("notification", replaced);
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        QTest::qWait(50); // until the program knows that it is shown
        QJsonObject replacement = message(u"b"_s);
        replacement[u"urgency"] = urgency;
        m_daemon->sendNotification("clear", {{u"id"_s, u"a"_s}});
        m_daemon->sendNotification("notification", replacement);
        QTRY_COMPARE(m_notifications->shown, 2U);
        QCOMPARE(m_notifications->visible.size(), 1);
        const auto notification = m_notifications->visible.first();
        QCOMPARE(notification.hints.contains(u"urgency"_s), hint.isValid());
        QCOMPARE(notification.hints[u"urgency"_s].toInt(), hint.toInt());
        QCOMPARE(notification.timeout, timeout);
    }

    void repeatedNotificationsAppear()
    {
        Fixture app;
        const Tray tray(&app.client, &app.service);
        const Notifications notifications(&app.client);
        QTRY_COMPARE(m_daemon->notificationStreams(), 1);

        // Cancelled and started again within the same second.
        const QJsonObject status = pending(300, u"reboot"_s);
        for (const uint times : {1U, 2U}) {
            m_daemon->setStatus(status);
            QTRY_COMPARE(m_notifications->visible.size(), 1);
            QCOMPARE(m_notifications->shown, times);
            QTest::qWait(50); // until the program knows that it is shown
            m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
            QTRY_VERIFY(m_notifications->visible.isEmpty());
        }

        // Replaced by Home Assistant with the same text.
        m_daemon->sendNotification("notification", message(u"a"_s));
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        QTest::qWait(50);
        m_daemon->sendNotification("clear", {{u"id"_s, u"a"_s}});
        m_daemon->sendNotification("notification", message(u"b"_s));
        QTRY_COMPARE(m_notifications->shown, 4U);
        QCOMPARE(m_notifications->visible.size(), 1);
    }

    void messageClearedWhileItAppears()
    {
        AgentClient client(socketPath());
        const Notifications notifications(&client);
        client.connectToAgent();
        QTRY_COMPARE(m_daemon->notificationStreams(), 1);

        // Before the server has been asked to show it.
        m_daemon->sendNotification("notification", message(u"a"_s));
        m_daemon->sendNotification("clear", {{u"id"_s, u"a"_s}});
        QTest::qWait(300);
        QCOMPARE(m_notifications->shown, 0U);

        // Before the server has confirmed it.
        m_notifications->hold = true;
        m_daemon->sendNotification("notification", message(u"b"_s));
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        m_daemon->sendNotification("clear", {{u"id"_s, u"b"_s}});
        QTest::qWait(100);
        m_notifications->release();
        QTRY_VERIFY(m_notifications->visible.isEmpty());
    }

    void unlockingIsAnnounced()
    {
        AgentClient client(socketPath());
        const Notifications notifications(&client);
        client.connectToAgent();
        QTRY_COMPARE(m_daemon->notificationStreams(), 1);
        m_daemon->sendNotification("unlocked", {});
        m_daemon->sendNotification("unlocked", {}); // locked and unlocked again at once
        QTRY_COMPARE(m_notifications->visible.size(), 2);
        QCOMPARE(m_notifications->visible.first().text, u"Home Assistant has unlocked the screen."_s);
    }

    void messageOpensItsLink_data()
    {
        QTest::addColumn<QJsonValue>("link");
        QTest::addColumn<bool>("opens");
        QTest::newRow("https") << QJsonValue(u"https://ha.example.com/lovelace/door?kiosk&a=1"_s) << true;
        QTest::newRow("http") << QJsonValue(u"http://ha.example.com:8123"_s) << true;
        QTest::newRow("none") << QJsonValue(QJsonValue::Null) << false;
        QTest::newRow("file") << QJsonValue(u"file:///etc/passwd"_s) << false;
        QTest::newRow("script") << QJsonValue(u"javascript:alert(1)"_s) << false;
        QTest::newRow("path") << QJsonValue(u"/lovelace/door"_s) << false;
    }

    void messageOpensItsLink()
    {
        QFETCH(const QJsonValue, link);
        QFETCH(const bool, opens);
        const QStringList opened = opens ? QStringList{link.toString()} : QStringList();
        // The buttons and the click work the same where the program itself has to close the notification.
        for (const QByteArray desktop : {"KDE", "GNOME"}) {
            qputenv("XDG_CURRENT_DESKTOP", desktop);
            m_opened.clear();
            m_token.clear();
            journal.clear();
            AgentClient client(socketPath());
            const Notifications notifications(&client);
            client.connectToAgent();
            QTRY_COMPARE(m_daemon->notificationStreams(), 1);

            m_daemon->sendNotification("notification", message(u"a"_s, {}, link));
            QTRY_COMPARE(m_notifications->visible.size(), 1);
            QCOMPARE(m_notifications->visible.first().hints[u"resident"_s].toBool(), desktop == "KDE");
            m_notifications->click(m_notifications->visible.firstKey(), opens ? u"Open link"_s : u"Close"_s);
            QTRY_VERIFY(m_notifications->visible.isEmpty());
            QTRY_COMPARE(m_opened, opened);
            QCOMPARE(m_token, opens ? QByteArray("token") : QByteArray());
            QVERIFY(!qEnvironmentVariableIsSet("XDG_ACTIVATION_TOKEN"));
            QCOMPARE(journal, QStringList());

            m_opened.clear();
            m_daemon->responses[u"POST /v1/notifications/action"_s] = {204, {}};
            m_daemon->sendNotification("notification", message(u"b"_s, {answerButton(u"VIEW"_s, u"View"_s, link)}));
            QTRY_COMPARE(m_notifications->visible.size(), 1);
            m_notifications->click(m_notifications->visible.firstKey(), u"View"_s);
            QTRY_COMPARE(journal, QStringList{uR"(POST /v1/notifications/action {"action":"VIEW","id":"b"})"_s});
            m_daemon->sendNotification("clear", {{u"id"_s, u"b"_s}});
            QTRY_VERIFY(m_notifications->visible.isEmpty());
            QCOMPARE(m_opened, opened);
            QTest::qWait(100);
            QCOMPARE(m_notifications->visible.size(), 0);
            m_daemon->drop();
        }
    }

    void failedAnswerIsReported_data()
    {
        QTest::addColumn<int>("status");
        QTest::addColumn<QByteArray>("code");
        QTest::addColumn<QString>("text");
        QTest::newRow("no connection") << 503 << QByteArray("not_connected") << u"no connection"_s;
        QTest::newRow("too late") << 404 << QByteArray("unknown_notification") << u"can't be answered any more"_s;
        QTest::newRow("another error") << 500 << QByteArray("<b>new</b>") << u"<b>"_s;
        QTest::newRow("no service") << 0 << QByteArray() << u"didn't respond"_s;
    }

    void failedAnswerIsReported()
    {
        QFETCH(const int, status);
        QFETCH(const QByteArray, code);
        QFETCH(const QString, text);
        qputenv("XDG_CURRENT_DESKTOP", "KDE");
        AgentClient client(socketPath());
        const Notifications notifications(&client);
        client.connectToAgent();
        QTRY_COMPARE(m_daemon->notificationStreams(), 1);
        m_daemon->sendNotification("notification", message(u"a"_s, {answerButton(u"OPEN"_s, u"Open"_s)}));
        QTRY_COMPARE(m_notifications->visible.size(), 1);

        m_daemon->hold = true;
        const uint id = m_notifications->visible.firstKey();
        m_notifications->click(id, u"Open"_s);
        m_notifications->click(id, u"Close"_s); // on its body, before it disappears
        QTRY_VERIFY(m_daemon->isHolding());
        QTRY_VERIFY(m_notifications->visible.isEmpty()); // no second click while it waits
        if (status)
            m_daemon->release({status, R"({"error":{"code":")" + code + R"(","message":")" + code + R"("}})"});
        else
            m_daemon->stop();

        // It can be answered later only when there was no connection to Home Assistant.
        const bool again = status == 503;
        QTRY_COMPARE(m_notifications->visible.size(), again ? 2 : 1);
        QStringList titles;
        for (const auto &notification : std::as_const(m_notifications->visible)) {
            titles << notification.title;
            if (notification.title != u"Front door")
                QVERIFY2(notification.text.contains(text), qPrintable(notification.text));
        }
        titles.sort();
        QCOMPARE(titles, again ? QStringList({u"Front door"_s, u"Home Assistant didn't get your answer"_s})
                               : QStringList{u"Home Assistant didn't get your answer"_s});
        QCOMPARE(journal.size(), 1);
        if (!again)
            return;
        m_daemon->responses[u"POST /v1/notifications/action"_s] = {204, {}};
        for (auto shown = m_notifications->visible.cbegin(); shown != m_notifications->visible.cend(); ++shown) {
            if (shown->title == u"Front door") {
                m_notifications->click(shown.key(), u"Open"_s);
                break;
            }
        }
        QTRY_COMPARE(journal.size(), 2);
        QCOMPARE(journal[0], journal[1]);
    }

    void oldServiceHasNoNotifications()
    {
        m_daemon->knowsNotifications = false;
        AgentClient client(socketPath());
        const Notifications notifications(&client);
        client.connectToAgent();
        QTRY_COMPARE(m_daemon->notificationRequests, 1);
        QTest::qWait(2500);
        QCOMPARE(m_daemon->notificationRequests, 1);
        QVERIFY(client.isConnected());
        QCOMPARE(m_notifications->shown, 0U);

        m_daemon->knowsNotifications = true; // upgraded
        m_daemon->drop();
        QTRY_COMPARE(m_daemon->notificationStreams(), 1);
    }

    void messageIsPlainText_data()
    {
        QTest::addColumn<QString>("text");
        QTest::newRow("tags") << u"<b>bold</b> <i>x</i> 1 < 2 > 0"_s;
        QTest::newRow("entities") << u"&amp; &lt; &lt;b&gt; & &#65; R&D"_s;
        QTest::newRow("picture") << uR"(<img src="http://ha.example.com/x.png"> <a href='https://x'>x</a>)"_s;
        QTest::newRow("line breaks") << u"First\nsecond\n\n  fourth  line"_s;
        QTest::newRow("empty") << QString();
    }

    void messageIsPlainText()
    {
        QFETCH(const QString, text);
        AgentClient client(socketPath());
        const Notifications notifications(&client);
        client.connectToAgent();
        QTRY_COMPARE(m_daemon->notificationStreams(), 1);
        QJsonObject notification = message(u"a"_s);
        notification[u"title"] = u"T "_s + text;
        notification[u"message"] = text;
        m_daemon->sendNotification("notification", notification);
        QTRY_COMPARE(m_notifications->visible.size(), 1);
        // This server doesn't know markup, so KNotification has removed it.
        QCOMPARE(m_notifications->visible.first().text, text);
        QCOMPARE(m_notifications->visible.first().title, u"T "_s + text);

        // Others get it with markup.
        const QString markup = NotificationText::escapedBody(text, true);
        QVERIFY(!markup.contains(u'<'));
        QTextDocument document;
        document.setHtml(u"<div style='white-space: pre-wrap'>"_s + markup);
        QCOMPARE(document.toPlainText(), text);

        // What Plasma would take for HTML or a shortcut, and what Qt shows on a button.
        const QString label = NotificationText::escapedLabel(text, false);
        QVERIFY(!Qt::mightBeRichText(label));
        static const QRegularExpression shortcut(u"&\\w"_s);
        QVERIFY(!label.contains(shortcut));
        QCOMPARE(QString(label).remove(u'\u2060'), text);
        QCOMPARE(QString(NotificationText::escapedLabel(text, true)).remove(u'\u2060').replace(u"&&"_s, u"&"_s), text);
    }

    // Quitting

    void quitAsksFirst()
    {
        Fixture app;
        Tray tray(&app.client, &app.service);
        app.window.present();
        QTRY_VERIFY(button(&app.window, u"Disable service"_s));
        quitAction(tray)->trigger();
        const QPointer<QMessageBox> question = messageBox();
        QVERIFY(question);
        QVERIFY(shows(question, u"The service stays on"_s));
        QVERIFY(!question->checkBox()->isChecked());
        QVERIFY(question->defaultButton() == button(question, u"Quit"_s));
        screenshot(question, u"quit"_s);

        // At logout the desktop asks every window to close. Qt ignores that for windows behind a modal dialog.
        QVERIFY(!QApplication::activeModalWidget());
        QVERIFY(question->close());
        QTRY_VERIFY(!question);

        quitAction(tray)->trigger();
        const QPointer<QMessageBox> again = messageBox();
        again->checkBox()->setChecked(true);
        quitAction(tray)->trigger();
        QCOMPARE(messageBox(), again.data());
        QVERIFY(again->checkBox()->isChecked());
        QVERIFY(!quits([&] { QTest::keyClick(again, Qt::Key_Escape); }, 300ms));
        QVERIFY(!again);

        QVERIFY(quits([&] {
            quitAction(tray)->trigger();
            QTest::keyClick(messageBox(), Qt::Key_Return);
        }));
        QCOMPARE(systemdCalls(), QStringList());
    }

    void quitDisablesTheService()
    {
        m_daemon->setStatus(pending(60));
        Fixture app;
        Tray tray(&app.client, &app.service);
        QTRY_VERIFY(app.client.isConnected());
        quitAction(tray)->trigger();
        QMessageBox *question = messageBox();
        QVERIFY(shows(question, Texts::shutdownTime(app.client.shutdownAt())));
        QTRY_COMPARE(m_notifications->shown, 1U);
        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_VERIFY(shows(question, u"you won't see any notifications"_s));
        question->checkBox()->click();
        journal.clear(); // of the settings read for the notification
        m_daemon->hold = true;
        QVERIFY(!quits([&] { button(question, u"Quit"_s)->click(); }, 300ms));

        // While it waits, a second Quit can't start it again.
        quitAction(tray)->trigger();
        QVERIFY(!messageBox()->checkBox()->isEnabled());
        QVERIFY(quits([&] { m_daemon->release({204, {}}); }));
        QCOMPARE(journal, (QStringList{u"DELETE /v1/shutdown"_s, u"DisableUnitFiles"_s, u"Reload"_s,
                                       u"DELETE /v1/shutdown"_s, u"StopUnit"_s}));
    }

    void failedDisablingDoesNotQuit_data()
    {
        QTest::addColumn<QString>("refuse");
        QTest::addColumn<QString>("error");
        QTest::newRow("password") << u"DisableUnitFiles"_s << u"cancelled or refused"_s;
        QTest::newRow("countdown") << QString() << u"couldn't be cancelled"_s;
    }

    void failedDisablingDoesNotQuit()
    {
        QFETCH(const QString, refuse);
        QFETCH(const QString, error);
        m_systemd->refuse = refuse;
        if (refuse.isEmpty())
            m_daemon->setStatus(pending(60));
        m_daemon->hold = true;
        Fixture app;
        Tray tray(&app.client, &app.service);
        QTRY_VERIFY(app.client.isConnected());
        quitAction(tray)->trigger();
        messageBox()->checkBox()->click();
        button(messageBox(), u"Quit"_s)->click();
        QTRY_VERIFY(journal.contains(u"DELETE /v1/shutdown"));

        // Another question, opened while it waits, offers the checkbox again after the failure.
        quitAction(tray)->trigger();
        QMessageBox *question = messageBox();
        QVERIFY(!question->checkBox()->isEnabled());
        QVERIFY(!quits([&] { m_daemon->release({refuse.isEmpty() ? 500 : 204, {}}); }, 500ms));
        QVERIFY(question->checkBox()->isEnabled());
        question->close();
        QVERIFY(messageBox());
        QVERIFY(shows(messageBox(), u"didn't quit"_s));
        QVERIFY(shows(messageBox(), error));
        QVERIFY(!systemdCalls().contains(u"StopUnit"));
        screenshot(messageBox(), u"quit-failed"_s);
        button(messageBox(), u"OK"_s)->click();
        QTRY_VERIFY(!messageBox());
    }

    void questionFollowsTheService()
    {
        Fixture app;
        Tray tray(&app.client, &app.service);
        QTRY_COMPARE(app.service.info().activeState, u"active"_s);
        quitAction(tray)->trigger();
        messageBox()->checkBox()->click();
        m_daemon->setStatus(pending(60));
        QTRY_VERIFY(shows(messageBox(), u"unless you also"_s));
        m_daemon->setStatus(pending(60, u"reboot"_s));
        QTRY_VERIFY(shows(messageBox(), u"will still restart at"_s));
        QVERIFY(shows(messageBox(), u"unless you also"_s));
        m_daemon->setStatus(pending(60));
        QTRY_VERIFY(shows(messageBox(), u"will still shut down at"_s));
        m_daemon->stop(); // logind counts down without the service too
        QTRY_VERIFY(!shows(messageBox(), u"stays on"_s));
        QVERIFY(shows(messageBox(), u"will still shut down"_s));
        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        m_daemon->start();
        m_systemd->setUnit(u"failed"_s, u"enabled"_s);
        QTRY_VERIFY(shows(messageBox(), u"isn't running now"_s));
        QVERIFY(messageBox()->checkBox()->isEnabled());
        m_systemd->setUnit(u"inactive"_s, u"disabled"_s);
        QTRY_VERIFY(shows(messageBox(), u"The service is disabled"_s));
        QVERIFY(!messageBox()->checkBox()->isEnabled());
        m_daemon->setStatus(pending(60));
        QTRY_VERIFY(shows(messageBox(), u"will still shut down"_s));
        QVERIFY(quits([] { button(messageBox(), u"Quit"_s)->click(); }));
        QCOMPARE(systemdCalls(), QStringList());

        // Nothing to ask about now.
        QVERIFY(quits([&] { quitAction(tray)->trigger(); }));
    }

    void quitWhileAnotherDialogIsOpen_data()
    {
        QTest::addColumn<bool>("questionFirst");
        QTest::newRow("question first") << true;
        QTest::newRow("question second") << false;
    }

    void quitWhileAnotherDialogIsOpen()
    {
        QFETCH(const bool, questionFirst);
        Fixture app;
        Tray tray(&app.client, &app.service);
        app.window.present();
        QTRY_VERIFY(app.client.isConnected());
        if (questionFirst)
            quitAction(tray)->trigger();
        QVERIFY(quits([&] {
            QTimer::singleShot(100ms, &app.window, [&] {
                quitAction(tray)->trigger();
                // Through the window, because a click sent to the button itself would get past the other dialog.
                const QAbstractButton *quit = button(messageBox(), u"Quit"_s);
                QTest::mouseClick(messageBox()->windowHandle(), Qt::LeftButton, {},
                                  quit->mapTo(messageBox(), quit->rect().center()));
            });
            button(&app.window, u"Disconnect…"_s)->click();
        }));
        QVERIFY(!journal.contains(u"DELETE /v1/pairing"));
    }

    // Texts

    void serviceStates_data()
    {
        QTest::addColumn<ServiceInfo>("info");
        QTest::addColumn<bool>("connected");
        QTest::addColumn<ServiceAction>("action");
        QTest::addColumn<QString>("text");

        const auto info = [](const QString &load, const QString &active, const QString &file, const QString &sub = {},
                             const QString &result = {}, int status = 0) {
            return ServiceInfo{load, active, sub, file, result, status};
        };
        const QString loaded = u"loaded"_s;
        const QString enabled = u"enabled"_s;
        const QString disabled = u"disabled"_s;
        using enum ServiceAction;
        QTest::newRow("no systemd") << ServiceInfo() << false << None << u"Unknown"_s;
        QTest::newRow("missing") << info(u"not-found"_s, u"inactive"_s, {}) << false << None << u"ha-computer-link package"_s;
        QTest::newRow("disabled") << info(loaded, u"inactive"_s, disabled) << false << Enable << u"Disabled"_s;
        QTest::newRow("stopped") << info(loaded, u"inactive"_s, enabled) << false << Enable << u"Stopped"_s;
        QTest::newRow("running") << info(loaded, u"active"_s, enabled) << true << Disable << u"Running"_s;
        QTest::newRow("no answer") << info(loaded, u"active"_s, enabled) << false << Disable << u"doesn't respond"_s;
        QTest::newRow("not at boot") << info(loaded, u"active"_s, disabled) << true << Enable << u"won't start"_s;
        QTest::newRow("starting") << info(loaded, u"activating"_s, enabled) << false << Disable << u"Starting"_s;
        QTest::newRow("stopping") << info(loaded, u"deactivating"_s, enabled) << false << None << u"Stopping"_s;
        QTest::newRow("failed") << info(loaded, u"failed"_s, enabled, {}, u"exit-code"_s, 3) << false << Restart
                                << u"code 3"_s;
        QTest::newRow("crashed") << info(loaded, u"failed"_s, enabled, {}, u"signal"_s) << false << Restart
                                 << u"crashed"_s;
        QTest::newRow("crash loop") << info(loaded, u"activating"_s, enabled, u"auto-restart"_s, u"exit-code"_s, 1)
                                    << false << Restart << u"code 1"_s;
        QTest::newRow("start limit") << info(loaded, u"failed"_s, enabled, {}, u"start-limit-hit"_s) << false << Restart
                                     << u"kept crashing"_s;
    }

    void serviceStates()
    {
        QFETCH(const ServiceInfo, info);
        QFETCH(const bool, connected);
        QFETCH(const QString, text);
        const ServiceView view = Texts::service(info, connected);
        QTEST(view.action, "action");
        QVERIFY2(view.text.contains(text), qPrintable(view.text));
    }

    void errorCodes_data()
    {
        QTest::addColumn<QString>("text");
        QTest::newRow("invalid_delay") << u"between 5 and 600"_s;
        QTest::newRow("invalid_url") << u"https://ha.example.com"_s;
        QTest::newRow("invalid_code") << u"8 digits"_s;
        QTest::newRow("already_paired") << u"another computer"_s;
        QTest::newRow("invalid_request") << u"Update"_s;
        QTest::newRow("invalid_key") << u"Pair it once more"_s;
        QTest::newRow("not_ready") << u"still starting"_s;
        QTest::newRow("agent_outdated") << u"on this computer"_s;
        QTest::newRow("integration_outdated") << u"Update HA Computer Link there"_s;
        QTest::newRow("websocket_blocked") << u"WebSocket"_s;
        QTest::newRow("replaced") << u"/etc/machine-id"_s;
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

    // Settings window

    void firstRun()
    {
        m_daemon->stop();
        m_daemon->setStatus(NotPaired);
        m_systemd->setUnit(u"inactive"_s, u"disabled"_s);
        Fixture app;
        app.window.present();
        QTRY_VERIFY(button(&app.window, u"Enable service"_s));
        QTRY_VERIFY(button(&app.window, u"Enable service"_s)->hasFocus());
        QVERIFY(!button(&app.window, u"Pair…"_s)->isEnabled());
        screenshot(&app.window, u"service-disabled"_s);

        m_daemon->start();
        button(&app.window, u"Enable service"_s)->click();
        QVERIFY(shows(&app.window, u"Waiting for authorization"_s));
        QVERIFY(!button(&app.window, u"Enable service"_s)->isEnabled());
        QTRY_VERIFY(button(&app.window, u"Disable service"_s));
        QTRY_VERIFY(app.client.isConnected());
        QTRY_VERIFY(button(&app.window, u"Pair…"_s)->hasFocus());
        QVERIFY(shows(&app.window, u"Next step: pair"_s));
        QVERIFY(!button(&app.window, u"Disconnect…"_s));
        QCOMPARE(systemdCalls(), (QStringList{u"EnableUnitFiles"_s, u"Reload"_s, u"StartUnit"_s}));
        screenshot(&app.window, u"not-paired"_s);

        // Paired from the terminal.
        m_daemon->setStatus(homeAssistant(u"connected"_s));
        QTRY_VERIFY(shows(&app.window, u"Connected since"_s));
        QVERIFY(!shows(&app.window, u"Next step"_s));
    }

    void focusStaysWhereTheUserPutIt()
    {
        m_daemon->setStatus(NotPaired);
        m_systemd->setUnit(u"active"_s, u"disabled"_s);
        Fixture app;
        app.window.present();
        QTRY_VERIFY(button(&app.window, u"Enable service"_s));
        QTRY_VERIFY(button(&app.window, u"Enable service"_s)->hasFocus());
        auto *delay = app.window.findChild<QSpinBox *>();
        QTRY_VERIFY(delay->isEnabled());
        openTab(&app.window, u"Power & Lock"_s);
        delay->setFocus();
        QSignalSpy changed(&app.client, &AgentClient::changed);
        m_daemon->setStatus({{u"hostname"_s, u"other-pc"_s}});
        QTRY_COMPARE(changed.count(), 1);
        QVERIFY(delay->hasFocus());
    }

    void narrowWindowShowsEverything()
    {
        Fixture app;
        app.window.present();
        QTRY_VERIFY(button(&app.window, u"Disable service"_s));
        QTRY_VERIFY(app.client.isConnected());
        QTest::qWait(100);
        app.window.resize(1, app.window.height());
        const QTabBar *bar = app.window.findChild<QTabWidget *>()->tabBar();
        QVERIFY(bar->sizeHint().width() <= app.window.width()); // both tab labels in full
        const QMap<QString, QStringList> tabs{{u"General"_s, {u"Disable service"_s, u"Pair again…"_s, u"Disconnect…"_s}},
                                              {u"Power & Lock"_s, {u"Cancel shutdown"_s,
                                                           u"Allow Home Assistant to unlock the screen"_s, u"Copy"_s}}};
        for (auto tab = tabs.begin(); tab != tabs.end(); ++tab) {
            openTab(&app.window, tab.key());
            QTest::qWait(100);
            for (const QString &text : tab.value()) {
                const QAbstractButton *candidate = button(&app.window, text);
                QVERIFY(candidate->width() >= candidate->minimumSizeHint().width());
                const QWidget *viewport = nullptr;
                const auto scrolls = app.window.findChildren<QScrollArea *>();
                for (const QScrollArea *scroll : scrolls) {
                    if (scroll->isVisible())
                        viewport = scroll->viewport();
                }
                const int right = candidate->mapTo(viewport, candidate->rect().topRight()).x();
                QVERIFY2(right < viewport->width(), qPrintable(text));
            }
        }
    }

    void opensWhereTheCountdownIs()
    {
        Fixture app;
        app.window.present();
        QTRY_VERIFY(app.client.isConnected());
        QCOMPARE(currentTab(&app.window), u"General"_s);

        // An open window stays where it is and keeps the changes.
        auto *delay = app.window.findChild<QSpinBox *>();
        QTRY_VERIFY(delay->isEnabled());
        delay->setValue(45);
        m_daemon->setStatus(pending(60));
        QTRY_VERIFY(app.client.shutdownAt().isValid());
        app.window.present();
        QCOMPARE(currentTab(&app.window), u"General"_s);
        QCOMPARE(delay->value(), 45);

        app.window.close();
        app.window.present();
        QCOMPARE(currentTab(&app.window), u"Power & Lock"_s);
        QVERIFY(button(&app.window, u"Cancel shutdown"_s)->isEnabled());
        QTRY_VERIFY(button(&app.window, u"Close"_s)->hasFocus());

        openTab(&app.window, u"General"_s);
        m_daemon->setStatus(pending(50));
        QTest::qWait(100);
        QCOMPARE(currentTab(&app.window), u"General"_s);

        openTab(&app.window, u"Power & Lock"_s);
        app.window.close();
        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_VERIFY(!app.client.shutdownAt().isValid());
        app.window.present();
        QCOMPARE(currentTab(&app.window), u"General"_s);
    }

    void firstStatusChoosesTheTab()
    {
        m_daemon->setStatus(pending(60));
        {
            Fixture app; // the window opens before the first status comes
            app.window.present();
            QVERIFY(!app.client.isConnected());
            QCOMPARE(currentTab(&app.window), u"General"_s);
            QTRY_COMPARE(currentTab(&app.window), u"Power & Lock"_s);
        }
        m_daemon->sendFirstEvent = false;
        Fixture late;
        late.window.present();
        QTRY_COMPARE(m_daemon->streams(), 1);
        QTest::qWait(1100);
        m_daemon->setStatus({});
        QTRY_VERIFY(late.client.isConnected());
        QCOMPARE(currentTab(&late.window), u"General"_s);
    }

    void focusStaysInTheVisibleTab()
    {
        m_daemon->setStatus(NotPaired);
        m_daemon->setStatus(pending(60));
        Fixture app;
        app.window.present();
        QTRY_COMPARE(currentTab(&app.window), u"Power & Lock"_s);
        QTRY_VERIFY(app.window.findChild<QSpinBox *>()->isEnabled());
        QVERIFY(button(&app.window, u"Close"_s)->hasFocus());
        // The next step waits for its tab. Ctrl+Tab works also from the buttons below the tabs.
        QAbstractButton *close = button(&app.window, u"Close"_s);
        close->setFocus();
        QTest::keyClick(close, Qt::Key_Tab, Qt::ControlModifier);
        QCOMPARE(currentTab(&app.window), u"General"_s);
        QTRY_VERIFY(button(&app.window, u"Pair…"_s)->hasFocus());
        QVERIFY(shows(&app.window, u"Next step: pair"_s));
        QTest::keyClick(app.window.focusWidget(), Qt::Key_Backtab, Qt::ControlModifier | Qt::ShiftModifier);
        QCOMPARE(currentTab(&app.window), u"Power & Lock"_s);
        QVERIFY(app.window.focusWidget()->isVisible());
        app.window.findChild<QSpinBox *>()->setFocus();
        QTest::keyClick(app.window.focusWidget(), Qt::Key_Tab, Qt::ControlModifier);
        QCOMPARE(currentTab(&app.window), u"General"_s);
        QTRY_VERIFY(button(&app.window, u"Disable service"_s));
        QVERIFY(!button(&app.window, u"Disable service"_s)->hasFocus());

        // The answer comes after the user has gone to the other tab.
        openTab(&app.window, u"General"_s);
        m_daemon->hold = true;
        button(&app.window, u"Disable service"_s)->setFocus();
        button(&app.window, u"Pair…"_s)->click();
        submitPairing(app.window, Url, u"12345678"_s);
        QTRY_VERIFY(m_daemon->isHolding());
        pairingDialog(app.window)->reject();
        openTab(&app.window, u"Power & Lock"_s);
        m_daemon->release({403, apiError("forbidden")});
        QTRY_VERIFY(shows(&app.window, u"Not changed"_s));
        QVERIFY(app.window.focusWidget()->isVisible());
    }

    void rejectedFieldInTheOtherTab()
    {
        m_daemon->responses[u"PATCH /v1/settings"_s] = {422, apiError("invalid_delay")};
        Fixture app;
        app.window.present();
        auto *delay = app.window.findChild<QSpinBox *>();
        QTRY_VERIFY(delay->isEnabled());
        delay->setValue(30);
        QCOMPARE(currentTab(&app.window), u"General"_s);
        button(&app.window, u"Apply"_s)->click();
        QTRY_VERIFY(shows(&app.window, u"between 5 and 600"_s));
        QCOMPARE(currentTab(&app.window), u"Power & Lock"_s);
        QVERIFY(delay->hasFocus());
        QCOMPARE(delay->value(), 30);
    }

    void refusedAuthorization()
    {
        m_systemd->setUnit(u"inactive"_s, u"disabled"_s);
        m_systemd->refuse = u"EnableUnitFiles"_s;
        Fixture app;
        app.window.present();
        QTRY_VERIFY(button(&app.window, u"Enable service"_s));
        button(&app.window, u"Enable service"_s)->click();
        QTRY_VERIFY(shows(&app.window, u"The service wasn't changed"_s));
        QVERIFY(button(&app.window, u"Enable service"_s)->hasFocus());
        QCOMPARE(systemdCalls(), QStringList{u"EnableUnitFiles"_s});
    }

    void missingUnit()
    {
        m_daemon->stop();
        m_systemd->setUnit(u"inactive"_s, {}, u"not-found"_s);
        Fixture app;
        app.window.present();
        QTRY_VERIFY(shows(&app.window, u"Install the ha-computer-link package"_s));
        for (const QString &text : {u"Enable service"_s, u"Disable service"_s, u"Restart service"_s})
            QVERIFY(!button(&app.window, text));
        screenshot(&app.window, u"service-missing"_s);
    }

    void failedService()
    {
        m_daemon->stop();
        m_systemd->setUnit(u"failed"_s, u"enabled"_s);
        m_systemd->setUnit({{u"Result"_s, u"exit-code"_s}, {u"ExecMainStatus"_s, 3}});
        Fixture app;
        app.window.present();
        QTRY_VERIFY(shows(&app.window, u"it exited with code 3"_s));
        screenshot(&app.window, u"service-failed"_s);
        button(&app.window, u"Restart service"_s)->click();
        QTRY_VERIFY(button(&app.window, u"Disable service"_s));
        QCOMPARE(systemdCalls(), (QStringList{u"ResetFailedUnit"_s, u"RestartUnit"_s}));
    }

    void disablingCancelsThePendingShutdown()
    {
        m_daemon->setStatus(pending(60));
        Fixture app;
        app.window.present();
        QTRY_VERIFY(app.client.isConnected());
        openTab(&app.window, u"General"_s);
        QTRY_VERIFY(button(&app.window, u"Disable service"_s));
        QTRY_COMPARE(journal, QStringList{u"GET /v1/settings"_s});
        journal.clear();

        button(&app.window, u"Disable service"_s)->click();
        QTRY_VERIFY(button(&app.window, u"Enable service"_s));
        QTRY_COMPARE(journal, (QStringList{u"DELETE /v1/shutdown"_s, u"DisableUnitFiles"_s, u"Reload"_s,
                                           u"DELETE /v1/shutdown"_s, u"StopUnit"_s}));
    }

    void disablingStopsWhenCancelFails()
    {
        m_daemon->setStatus(pending(60));
        m_daemon->responses[u"DELETE /v1/shutdown"_s] = {500, apiError("internal")};
        Fixture app;
        app.window.present();
        QTRY_VERIFY(app.client.isConnected());
        openTab(&app.window, u"General"_s);
        QTRY_VERIFY(button(&app.window, u"Disable service"_s));
        button(&app.window, u"Disable service"_s)->click();
        QTRY_VERIFY(shows(&app.window, u"couldn't be cancelled"_s));
        QCOMPARE(systemdCalls(), QStringList());

        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_VERIFY(!shows(&app.window, u"couldn't be cancelled"_s));
    }

    void failedCancelMessageGoesAway()
    {
        m_daemon->setStatus(pending(60));
        m_daemon->responses[u"DELETE /v1/shutdown"_s] = {500, apiError("internal")};
        Fixture app;
        app.window.present();
        QTRY_COMPARE(currentTab(&app.window), u"Power & Lock"_s);
        QTRY_VERIFY(button(&app.window, u"Cancel shutdown"_s)->isEnabled());
        button(&app.window, u"Cancel shutdown"_s)->click();
        QTRY_VERIFY(shows(&app.window, u"couldn't be cancelled"_s));
        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_VERIFY(!shows(&app.window, u"couldn't be cancelled"_s));
    }

    void readyAndCountingDown()
    {
        Fixture app;
        app.window.present();
        QTRY_VERIFY(shows(&app.window, u"Connected since"_s));
        QCOMPARE(field(&app.window, u"Address:"_s)->text(), Url);
        QVERIFY(!shows(&app.window, u"Last error:"_s));
        QTRY_VERIFY(app.window.findChild<QSpinBox *>()->value() == 15);
        screenshot(&app.window, u"ready-general"_s);
        openTab(&app.window, u"Power & Lock"_s);
        QVERIFY(!button(&app.window, u"Cancel shutdown"_s)->isEnabled());
        QVERIFY(!button(&app.window, u"Apply"_s)->isEnabled());
        button(&app.window, u"Copy"_s)->click();
        QCOMPARE(QApplication::clipboard()->text(), u"aa:bb:cc:dd:ee:ff"_s);
        screenshot(&app.window, u"ready-power"_s);

        m_daemon->setStatus(pending(12));
        const auto secondsLeft = [&app] {
            const auto labels = app.window.findChildren<QLabel *>();
            for (const QLabel *label : labels) {
                static const QRegularExpression countdown(u", in (\\d+) s$"_s);
                if (const auto match = countdown.match(label->text()); match.hasMatch())
                    return match.capturedView(1).toInt();
            }
            return -1;
        };
        QTRY_VERIFY(secondsLeft() > 0);
        // What the window system sends when the user minimizes the window and restores it.
        QHideEvent minimized;
        QShowEvent restored;
        QSpontaneKeyEvent::setSpontaneous(&minimized);
        QSpontaneKeyEvent::setSpontaneous(&restored);
        qApp->notify(&app.window, &minimized);
        qApp->notify(&app.window, &restored);
        for (int i = 0, last = secondsLeft(); i < 3; ++i, --last) {
            QTRY_VERIFY(secondsLeft() != last);
            QCOMPARE(secondsLeft(), last - 1);
        }
        screenshot(&app.window, u"counting-down"_s);
        button(&app.window, u"Cancel shutdown"_s)->click();
        QTRY_VERIFY(journal.contains(u"DELETE /v1/shutdown"));
        m_daemon->setStatus({{u"shutdown"_s, QJsonValue::Null}});
        QTRY_VERIFY(!button(&app.window, u"Cancel shutdown"_s)->isEnabled());
    }

    void warnings()
    {
        m_daemon->setStatus({{u"network"_s, QJsonObject{{u"interface"_s, u"wlan0"_s},
                                                       {u"mac"_s, u"aa:bb:cc:dd:ee:ff"_s},
                                                       {u"type"_s, u"wifi"_s},
                                                       {u"wake_on_lan"_s, u"disabled"_s}}}});
        m_daemon->setStatus(homeAssistant(u"connecting"_s, Url, u"certificate_untrusted"_s));
        Fixture app;
        app.window.present();
        QTRY_VERIFY(shows(&app.window, u"doesn't trust the certificate"_s));
        QVERIFY(shows(&app.window, u"Last error:"_s));
        QVERIFY(!shows(&app.window, u"isn't encrypted"_s));
        screenshot(&app.window, u"certificate-error"_s);
        openTab(&app.window, u"Power & Lock"_s);
        QVERIFY(shows(&app.window, u"Warning: disabled"_s));
        QVERIFY(shows(&app.window, u"needs a cable"_s));
        screenshot(&app.window, u"warnings-power"_s);
    }

    void changesSettings()
    {
        Fixture app;
        app.window.present();
        auto *delay = app.window.findChild<QSpinBox *>();
        QTRY_VERIFY(delay->isEnabled());
        QAbstractButton *apply = button(&app.window, u"Apply"_s);
        journal.clear();

        // Only what changed is sent. Updates from the daemon don't touch the fields.
        delay->setValue(30);
        m_daemon->setStatus({{u"hostname"_s, u"other-pc"_s}});
        m_daemon->hold = true;
        openTab(&app.window, u"Power & Lock"_s);
        delay->setFocus();
        QTest::keyClick(delay, Qt::Key_Return);
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"shutdown_delay_seconds\":30}"_s});
        QVERIFY(shows(&app.window, u"Waiting for authorization"_s));
        QVERIFY(!delay->isEnabled());
        QVERIFY(!apply->isEnabled());

        m_daemon->release({403, apiError("forbidden")});
        QTRY_VERIFY(shows(&app.window, u"Not changed"_s));
        QCOMPARE(delay->value(), 30);
        QVERIFY(delay->hasFocus());
        QVERIFY(apply->isEnabled());

        m_daemon->responses[u"PATCH /v1/settings"_s] = {200, R"({"shutdown_delay_seconds":30})"};
        apply->click();
        QTRY_VERIFY(shows(&app.window, u"Saved."_s));
        QVERIFY(!apply->isEnabled());
    }

    void allowsUnlocking()
    {
        Fixture app;
        app.window.present();
        auto *allow = app.window.findChild<QCheckBox *>();
        QTRY_VERIFY(allow->isEnabled());
        QVERIFY(!allow->isChecked());
        openTab(&app.window, u"Power & Lock"_s);
        auto *delay = app.window.findChild<QSpinBox *>();
        delay->setFocus();
        QTest::keyClick(delay, Qt::Key_Tab);
        QVERIFY(allow->hasFocus());
        QVERIFY(shows(&app.window, u"without the password"_s));
        QVERIFY(!shows(&app.window, u"doesn't work with an http://"_s));
        journal.clear();
        m_daemon->responses[u"PATCH /v1/settings"_s] = {200, R"({"shutdown_delay_seconds":15,"allow_unlock":true})"};
        allow->click();
        button(&app.window, u"Apply"_s)->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"allow_unlock\":true}"_s});
        QTRY_VERIFY(shows(&app.window, u"Saved."_s));
        QVERIFY(allow->isChecked());

        // Over http:// it can still be turned off, but not on again.
        m_daemon->setStatus(homeAssistant(u"connected"_s, u"http://homeassistant.local:8123"_s));
        QTRY_VERIFY(shows(&app.window, u"doesn't work with an http://"_s));
        QVERIFY(allow->isEnabled());
        QVERIFY(allow->isChecked());
        journal.clear();
        m_daemon->responses[u"PATCH /v1/settings"_s] = {200, Settings};
        allow->click();
        button(&app.window, u"Apply"_s)->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"allow_unlock\":false}"_s});
        QTRY_VERIFY(shows(&app.window, u"Saved."_s));
        QVERIFY(!allow->isEnabled());

        // A choice that wasn't saved is dropped.
        m_daemon->setStatus(homeAssistant(u"connected"_s));
        QTRY_VERIFY(allow->isEnabled());
        allow->click();
        m_daemon->setStatus(homeAssistant(u"connected"_s, u"http://homeassistant.local:8123"_s));
        QTRY_VERIFY(!allow->isEnabled());
        QVERIFY(!allow->isChecked());
        QVERIFY(!button(&app.window, u"Apply"_s)->isEnabled());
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
        QTRY_VERIFY(app.window.findChild<QCheckBox *>()->isChecked());

        journal.clear();
        button(&app.window, u"Apply"_s)->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"shutdown_delay_seconds\":45}"_s});

        app.window.close();
        app.window.present();
        QCOMPARE(delay->value(), 20);
        QVERIFY(!button(&app.window, u"Apply"_s)->isEnabled());

        app.window.showMinimized();
        app.window.present();
        QVERIFY(!app.window.isMinimized());
    }

    void pairs()
    {
        m_daemon->setStatus(NotPaired);
        Fixture app;
        app.window.present();
        QTRY_VERIFY(app.client.isConnected());
        QTRY_VERIFY(button(&app.window, u"Pair…"_s)->isEnabled());
        button(&app.window, u"Pair…"_s)->click();
        QPointer<PairingDialog> dialog = pairingDialog(app.window);
        QVERIFY(dialog);
        QLineEdit *url = field(dialog, u"Address:"_s);
        QLineEdit *code = field(dialog, u"Code:"_s);
        QAbstractButton *pair = button(dialog, u"Pair"_s);
        QTRY_VERIFY(url->hasFocus());
        QVERIFY(!pair->isEnabled());
        QVERIFY(shows(dialog, u"Add integration"_s));
        QVERIFY(!url->accessibleDescription().isEmpty() && !code->accessibleDescription().isEmpty());
        screenshot(dialog, u"pairing"_s);

        // The warning comes before anything is sent.
        url->setText(u"http://homeassistant.local:8123"_s);
        QVERIFY(shows(dialog, u"isn't encrypted"_s));
        code->setText(u"1234-5678"_s);
        screenshot(dialog, u"pairing-http"_s);
        url->setText(u" https://ha.example.com "_s);
        QVERIFY(!shows(dialog, u"isn't encrypted"_s));

        // Enter pressed twice sends one request and doesn't close the dialog.
        journal.clear();
        m_daemon->hold = true;
        QTest::keyClick(url, Qt::Key_Return);
        QTest::keyClick(dialog->focusWidget(), Qt::Key_Return);
        QTRY_VERIFY(m_daemon->isHolding());
        QCOMPARE(journal, QStringList{
                              u"POST /v1/pairing {\"code\":\"1234-5678\",\"url\":\"https://ha.example.com\"}"_s});
        QVERIFY(dialog && dialog->isVisible());
        QVERIFY(shows(dialog, u"Waiting for authorization"_s));
        QVERIFY(!pair->isEnabled());
        QVERIFY(code->isReadOnly());

        // An error keeps what has been entered.
        m_daemon->release({422, apiError("invalid_code")});
        QTRY_VERIFY(shows(dialog, u"This code is wrong"_s));
        QCOMPARE(url->text().trimmed(), Url);
        QCOMPARE(code->text(), u"1234-5678"_s);
        QVERIFY(code->hasFocus() && !code->isReadOnly());
        QCOMPARE(code->selectedText(), code->text());
        screenshot(dialog, u"pairing-invalid-code"_s);
        m_daemon->responses[u"POST /v1/pairing"_s] = {422, apiError("invalid_url")};
        pair->click();
        QTRY_VERIFY(shows(dialog, u"This address isn't valid"_s));
        QVERIFY(url->hasFocus());
        m_daemon->responses[u"POST /v1/pairing"_s] = {403, apiError("forbidden")};
        pair->click();
        QTRY_VERIFY(shows(dialog, u"Not changed"_s));

        m_daemon->responses[u"POST /v1/pairing"_s] = {204, {}};
        pair->click();
        QTRY_VERIFY(!dialog);
        QVERIFY(shows(&app.window, u"Paired with Home Assistant"_s));
        m_daemon->setStatus(homeAssistant(u"connected"_s));
        QTRY_VERIFY(shows(&app.window, u"Connected since"_s));
        QVERIFY(button(&app.window, u"Pair again…"_s));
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

    void disconnects()
    {
        Fixture app;
        app.window.present();
        QTRY_VERIFY(app.client.isConnected());
        const auto answerQuestion = [&app](const QString &text) {
            QTimer::singleShot(100, &app.window, [&app, text] {
                auto *question = app.window.findChild<QMessageBox *>();
                QVERIFY(question);
                QVERIFY(question->defaultButton() == button(question, u"Cancel"_s));
                screenshot(question, u"disconnect"_s);
                button(question, text)->click();
            });
            button(&app.window, u"Disconnect…"_s)->click();
        };
        answerQuestion(u"Cancel"_s);
        QTest::qWait(100);
        QVERIFY(!journal.contains(u"DELETE /v1/pairing"));

        m_daemon->responses[u"DELETE /v1/pairing"_s] = {403, apiError("forbidden")};
        answerQuestion(u"Disconnect"_s);
        QTRY_VERIFY(shows(&app.window, u"Not changed"_s));

        m_daemon->responses[u"DELETE /v1/pairing"_s] = {204, {}};
        answerQuestion(u"Disconnect"_s);
        QTRY_VERIFY(shows(&app.window, u"Disconnected from"_s));
        m_daemon->setStatus(NotPaired);
        QTRY_VERIFY(button(&app.window, u"Pair…"_s));
        // The offscreen platform doesn't activate the window again after the question.
        QCOMPARE(app.window.focusWidget(), button(&app.window, u"Pair…"_s));
        QVERIFY(!button(&app.window, u"Disconnect…"_s));
        QVERIFY(shows(&app.window, u"Disconnected from"_s));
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

    // The program itself

    void launchOpensTheWindowUnlessPaired_data()
    {
        QTest::addColumn<QJsonObject>("status");
        QTest::addColumn<QString>("active");
        QTest::addColumn<bool>("runs");
        QTest::addColumn<bool>("opens");
        QTest::newRow("paired") << homeAssistant(u"connected"_s) << u"active"_s << true << false;
        QTest::newRow("Home Assistant doesn't answer")
            << homeAssistant(u"connecting"_s) << u"active"_s << true << false;
        QTest::newRow("not paired") << NotPaired << u"active"_s << true << true;
        QTest::newRow("stopped") << homeAssistant(u"connected"_s) << u"inactive"_s << false << true;
        QTest::newRow("failed") << homeAssistant(u"connected"_s) << u"failed"_s << false << true;
    }

    void launchOpensTheWindowUnlessPaired()
    {
        QFETCH(const QJsonObject, status);
        QFETCH(const QString, active);
        QFETCH(const bool, runs);
        QFETCH(const bool, opens);
        m_systemd->setUnit(active, u"enabled"_s);
        m_daemon->setStatus(status);
        if (!runs)
            m_daemon->stop();
        qputenv("XDG_ACTIVATION_TOKEN", "token");
        Fixture gui;
        gui.window.presentUnlessPaired();
        QVERIFY(!gui.window.isVisible());
        if (opens) {
            QTRY_VERIFY_WITH_TIMEOUT(gui.window.isVisible(), 2s); // doesn't wait for the service in vain
            QCOMPARE(qgetenv("XDG_ACTIVATION_TOKEN"), "token"); // for the window
        } else {
            QTRY_VERIFY(gui.client.isConnected());
            QVERIFY(!qEnvironmentVariableIsSet("XDG_ACTIVATION_TOKEN"));
            // Nothing opens it later either.
            m_daemon->setStatus(NotPaired);
            QTest::qWait(3200);
            QVERIFY(!gui.window.isVisible());
        }
        qunsetenv("XDG_ACTIVATION_TOKEN");
    }

    void launchDoesNotWaitForever()
    {
        m_daemon->sendFirstEvent = false;
        Fixture gui;
        gui.window.presentUnlessPaired();
        QTest::qWait(1000);
        QVERIFY(!gui.window.isVisible());
        QTRY_VERIFY(gui.window.isVisible());
    }

    void launchTwiceWhileDeciding()
    {
        m_daemon->sendFirstEvent = false;
        Fixture gui;
        gui.window.presentUnlessPaired();
        gui.window.present(); // the second launch
        QVERIFY(gui.window.isVisible());
        gui.window.close();
        QTest::qWait(3200);
        QVERIFY(!gui.window.isVisible());
    }

    void singleInstance()
    {
        qputenv("HA_COMPUTER_LINK_SOCKET", socketPath().toUtf8());
        QProcess first;
        first.setProcessChannelMode(QProcess::ForwardedChannels);
        first.start(QStringLiteral(TRAY_BINARY), {u"--background"_s});
        QTRY_COMPARE(m_daemon->streams(), 1);
        QTest::qWait(300);
        QVERIFY(journal.isEmpty()); // An open window loads the settings.

        QProcess second;
        second.start(QStringLiteral(TRAY_BINARY), {u"--background"_s});
        QTRY_COMPARE(second.state(), QProcess::NotRunning);
        QCOMPARE(second.exitCode(), 0);
        QVERIFY(journal.isEmpty());

        second.start(QStringLiteral(TRAY_BINARY), {});
        QTRY_COMPARE(second.state(), QProcess::NotRunning);
        QCOMPARE(second.exitCode(), 0);
        QTRY_COMPARE(journal, QStringList{u"GET /v1/settings"_s});
        QCOMPARE(first.state(), QProcess::Running);

        first.terminate();
        QVERIFY(first.waitForFinished());

        first.start(QStringLiteral(TRAY_BINARY), {});
        QTRY_COMPARE(journal.size(), 2);
        first.terminate();
        QVERIFY(first.waitForFinished());
    }

    void backgroundFollowsTheService_data()
    {
        QTest::addColumn<QString>("load");
        QTest::addColumn<QString>("active");
        QTest::addColumn<QString>("unitFile");
        QTest::addColumn<bool>("stays");
        QTest::newRow("disabled") << u"loaded"_s << u"inactive"_s << u"disabled"_s << false;
        QTest::newRow("failed once, disabled") << u"loaded"_s << u"failed"_s << u"disabled"_s << false;
        QTest::newRow("masked") << u"masked"_s << u"inactive"_s << u"masked"_s << false;
        QTest::newRow("not installed") << u"not-found"_s << u"inactive"_s << QString() << false;
        QTest::newRow("enabled, failed") << u"loaded"_s << u"failed"_s << u"enabled"_s << true;
        QTest::newRow("enabled, stopped") << u"loaded"_s << u"inactive"_s << u"enabled"_s << true;
        QTest::newRow("enabled until a restart") << u"loaded"_s << u"inactive"_s << u"enabled-runtime"_s << true;
        QTest::newRow("disabled, running") << u"loaded"_s << u"active"_s << u"disabled"_s << true;
        QTest::newRow("no answer") << QString() << QString() << QString() << true;
    }

    void backgroundFollowsTheService()
    {
        QFETCH(const QString, load);
        QFETCH(const QString, active);
        QFETCH(const QString, unitFile);
        QFETCH(const bool, stays);
        m_systemd->setUnit(active, unitFile, load);
        if (load.isEmpty())
            m_systemd->refuse = u"LoadUnit"_s;
        qputenv("HA_COMPUTER_LINK_SOCKET", socketPath().toUtf8());
        QProcess tray;
        tray.setProcessChannelMode(QProcess::ForwardedChannels);
        tray.start(QStringLiteral(TRAY_BINARY), {u"--background"_s});
        if (stays) {
            QTRY_COMPARE(m_daemon->streams(), 1);
            QTest::qWait(300);
            QCOMPARE(tray.state(), QProcess::Running);
            tray.terminate();
            QVERIFY(tray.waitForFinished());
        } else {
            QTRY_COMPARE(tray.state(), QProcess::NotRunning);
            QCOMPARE(tray.exitStatus(), QProcess::NormalExit);
            QCOMPARE(tray.exitCode(), 0);
            QCOMPARE(m_daemon->streams(), 0);
        }
    }

    void launchWhileBackgroundIsDeciding()
    {
        m_systemd->setUnit(u"inactive"_s, u"disabled"_s);
        m_systemd->hold = true;
        qputenv("HA_COMPUTER_LINK_SOCKET", socketPath().toUtf8());
        QProcess first;
        first.setProcessChannelMode(QProcess::ForwardedChannels);
        first.start(QStringLiteral(TRAY_BINARY), {u"--background"_s});
        QTRY_VERIFY(m_systemd->isHolding());
        QCOMPARE(m_daemon->streams(), 0);

        QProcess second;
        second.start(QStringLiteral(TRAY_BINARY), {});
        QTRY_COMPARE(second.state(), QProcess::NotRunning);
        QCOMPARE(second.exitCode(), 0);
        QTRY_COMPARE(journal, QStringList{u"GET /v1/settings"_s});

        m_systemd->release();
        QTest::qWait(300);
        QCOMPARE(first.state(), QProcess::Running);
        first.terminate();
        QVERIFY(first.waitForFinished());
    }

private:
    struct Fixture {
        AgentClient client{socketPath()};
        ServiceControl service{&client};
        SettingsWindow window{&client, &service};

        Fixture() { client.connectToAgent(); }
    };

    static QAction *quitAction(const Tray &tray)
    {
        return tray.findChild<QSystemTrayIcon *>()->contextMenu()->actions().last();
    }

    // The dialog about quitting.
    static QMessageBox *messageBox()
    {
        const auto widgets = QApplication::topLevelWidgets();
        for (QWidget *widget : widgets) {
            auto *box = qobject_cast<QMessageBox *>(widget);
            if (box && box->isVisible() && box->windowTitle() == u"Quit")
                return box;
        }
        return nullptr;
    }

    static PairingDialog *pairingDialog(const SettingsWindow &window) { return window.findChild<PairingDialog *>(); }

    static void submitPairing(const SettingsWindow &window, const QString &url, const QString &code)
    {
        const PairingDialog *dialog = pairingDialog(window);
        field(dialog, u"Address:"_s)->setText(url);
        field(dialog, u"Code:"_s)->setText(code);
        button(dialog, u"Pair"_s)->click();
    }

    // Whether the application quits after `action`. It can only quit inside exec().
    static bool quits(const std::function<void()> &action, std::chrono::milliseconds timeout = 5s)
    {
        QTimer::singleShot(0, qApp, action);
        QTimer limit;
        limit.callOnTimeout([] { QCoreApplication::exit(1); });
        limit.start(timeout);
        return QApplication::exec() == 0;
    }

    static QString socketPath()
    {
        static const QTemporaryDir directory;
        return directory.filePath(u"agent.sock"_s);
    }

    void sendChunk(const QByteArray &data)
    {
        m_daemon->sendRaw(data);
        QTest::qWait(1);
    }

    static QStringList systemdCalls()
    {
        QStringList calls = journal;
        calls.removeIf([](const QString &entry) { return entry.contains(u'/'); });
        return calls;
    }

    QDBusConnection m_bus{QString()};
    std::unique_ptr<FakeNotifications> m_notifications;
    std::unique_ptr<FakeSystemd> m_systemd;
    std::unique_ptr<FakeDaemon> m_daemon;
    QStringList m_opened; // in the browser
    QByteArray m_token; // that the browser got
    inline static QStringList m_announced; // to screen readers
};

int main(int argc, char *argv[])
{
    // A private bus stands in for both the session and the system bus, so that no test reaches the real ones.
    QTemporaryDir directory;
    QFile config(directory.filePath(u"bus.conf"_s));
    if (!config.open(QIODevice::WriteOnly))
        return 1;
    config.write("<busconfig><type>session</type><listen>unix:dir=" + directory.path().toUtf8()
                 + R"(</listen><policy context="default"><allow send_destination="*" eavesdrop="true"/>)"
                   R"(<allow eavesdrop="true"/><allow own="*"/></policy></busconfig>)");
    config.close();
    QProcess bus;
    bus.start(QStringLiteral(DBUS_DAEMON), {u"--nofork"_s, u"--print-address"_s, u"--config-file="_s + config.fileName()});
    if (!bus.waitForReadyRead())
        qFatal("dbus-daemon didn't start");
    const QByteArray address = bus.readLine().trimmed();
    qputenv("DBUS_SESSION_BUS_ADDRESS", address);
    qputenv("DBUS_SYSTEM_BUS_ADDRESS", address);

    qputenv("XDG_CONFIG_HOME", directory.path().toUtf8());
    qputenv("XDG_DATA_DIRS", DATA_DIR ":/usr/local/share:/usr/share");
    qputenv("LC_ALL", "C.UTF-8");
    qputenv("TZ", "UTC");
    qputenv("QT_QPA_PLATFORM", "offscreen");

    int result = 0;
    {
        QApplication app(argc, argv);
        QApplication::setApplicationName(u"ha-computer-link"_s);
        QApplication::setQuitOnLastWindowClosed(false);
        // Only the icons from the source tree, not the installed ones.
        QIcon::setThemeSearchPaths({QStringLiteral(DATA_DIR "/icons")});
        QIcon::setThemeName(u"hicolor"_s);
        TestGui test;
        result = QTest::qExec(&test, argc, argv);
    }
    bus.terminate();
    bus.waitForFinished();
    return result;
}

#include "test_gui.moc"
