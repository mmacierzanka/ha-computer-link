#include "testhelpers.h"
#include "texts.h"
#include "translations.h"

#include <QAccessible>
#include <QApplication>
#include <QCheckBox>
#include <QImage>
#include <QLayout>
#include <QLibraryInfo>
#include <QSignalSpy>
#include <QSpinBox>
#include <QTranslator>
#include <QWindow>

using namespace std::chrono_literals;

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
        QTest::newRow("invalid_url") << u"https://ha.example.com"_s;
        QTest::newRow("invalid_code") << u"8 digits"_s;
        QTest::newRow("already_paired") << u"another computer"_s;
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
        QVERIFY(!button(&app.window, u"Apply"_s)->isEnabled());

        // What the user has changed stays, also a number that isn't complete.
        auto *allow = app.window.findChild<QCheckBox *>();
        delay->setValue(45);
        change(R"({"shutdown_delay_seconds":30,"allow_unlock":true})");
        QTRY_VERIFY(allow->isChecked());
        QCOMPARE(delay->value(), 45);
        delay->setValue(30);
        delay->findChild<QLineEdit *>()->setText(u"4 s"_s);
        change(R"({"shutdown_delay_seconds":25,"allow_unlock":false})");
        QTRY_VERIFY(!allow->isChecked());
        QCOMPARE(delay->cleanText(), u"4"_s);
        QVERIFY(!button(&app.window, u"Apply"_s)->isEnabled());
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
