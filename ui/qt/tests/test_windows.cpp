#include "adminrequest.h"
#include "desktopnotification.h"
#include "security.h"
#include "testhelpers.h"
#include "texts.h"
#include "toast.h"

#include <QApplication>
#include <QCheckBox>
#include <QDir>
#include <QElapsedTimer>
#include <QFile>
#include <QFontDatabase>
#include <QMessageBox>
#include <QNetworkReply>
#include <QPainter>
#include <QProcess>
#include <QScopeGuard>
#include <QSignalSpy>
#include <QSpinBox>
#include <QStyleOptionTab>
#include <QTabBar>
#include <QVersionNumber>

#include <winrt/Windows.Data.Xml.Dom.h>
#include <winrt/base.h>

#include <sddl.h>

#include <algorithm>
#include <future>
#include <thread>

using namespace std::chrono_literals;

using State = ServiceInfo::State;
using Start = ServiceInfo::Start;

namespace
{
const QString Administrators = u"S-1-5-32-544"_s;
const QByteArray Hello = "{\"ready\":true}\n";

// These start programs as administrator, which on a real computer asks the user and may change its service.
bool allowsSystemTests()
{
    return qEnvironmentVariableIsSet("HA_COMPUTER_LINK_SYSTEM_TESTS") && qEnvironmentVariable("GITHUB_ACTIONS") == u"true";
}

bool isElevated()
{
    BYTE administrators[SECURITY_MAX_SID_SIZE];
    DWORD size = sizeof administrators;
    BOOL member = FALSE;
    return CreateWellKnownSid(WinBuiltinAdministratorsSid, nullptr, administrators, &size)
        && CheckTokenMembership(nullptr, administrators, &member) && member;
}

// A token of this user as in a program that doesn't run elevated.
winrt::handle ordinaryToken()
{
    winrt::handle own;
    winrt::handle restricted;
    winrt::handle result;
    PSID administrators = nullptr;
    ConvertStringSidToSidW(L"S-1-5-32-544", &administrators);
    SID_AND_ATTRIBUTES disabled{administrators, 0};
    if (!OpenProcessToken(GetCurrentProcess(), TOKEN_DUPLICATE | TOKEN_QUERY | TOKEN_ASSIGN_PRIMARY, own.put())
        || !CreateRestrictedToken(own.get(), 0, 1, &disabled, 0, nullptr, 0, nullptr, restricted.put())
        || !DuplicateTokenEx(restricted.get(), MAXIMUM_ALLOWED, nullptr, SecurityImpersonation, TokenImpersonation,
                             result.put()))
        qFatal("No token for the test");
    LocalFree(administrators);
    return result;
}

winrt::file_handle openPipe(const QString &name)
{
    for (int i = 0; i < 500; ++i) {
        winrt::file_handle pipe(CreateFileW(name.toStdWString().c_str(), GENERIC_READ | GENERIC_WRITE, 0, nullptr,
                                            OPEN_EXISTING, SECURITY_SQOS_PRESENT | SECURITY_IDENTIFICATION, nullptr));
        if (pipe || GetLastError() != ERROR_PIPE_BUSY)
            return pipe;
        Sleep(10);
    }
    return {};
}

// Connects to the GUI like the helper and returns what it got.
QByteArray talk(const QString &id, const QByteArray &hello, const QByteArray &answer, bool elevated = true)
{
    if (!elevated)
        SetThreadToken(nullptr, ordinaryToken().get());
    const winrt::file_handle pipe = openPipe(uR"(\\.\pipe\ha-computer-link-request-)"_s + id);
    RevertToSelf();
    if (!pipe)
        return "no pipe";
    DWORD count = 0;
    WriteFile(pipe.get(), hello.constData(), DWORD(hello.size()), &count, nullptr);
    char buffer[4096];
    if (!ReadFile(pipe.get(), buffer, sizeof buffer, &count, nullptr))
        return {};
    const QByteArray request(buffer, count);
    if (!answer.isEmpty()) {
        WriteFile(pipe.get(), answer.constData(), DWORD(answer.size()), &count, nullptr);
        FlushFileBuffers(pipe.get());
    }
    return request;
}

std::shared_ptr<void> newEvent()
{
    return {CreateEventW(nullptr, TRUE, FALSE, nullptr), CloseHandle};
}

AdminAnswer request(const HelperLaunch &launch, std::chrono::milliseconds patience = 5s)
{
    return sendAdminRequest("DELETE", u"/v1/pairing"_s, {}, launch, newEvent(), patience);
}

// A service with a single instance of the pipe, for one request.
class NativeService
{
public:
    explicit NativeService(const QString &owner)
    {
        SECURITY_ATTRIBUTES security{sizeof security, nullptr, FALSE};
        const QString access = u"O:%1D:(A;;GA;;;WD)"_s.arg(owner);
        if (!ConvertStringSecurityDescriptorToSecurityDescriptorW(access.toStdWString().c_str(), SDDL_REVISION_1,
                                                                  &security.lpSecurityDescriptor, nullptr))
            qFatal("Wrong security descriptor");
        m_pipe.attach(CreateNamedPipeW(name.toStdWString().c_str(), PIPE_ACCESS_DUPLEX, PIPE_TYPE_BYTE | PIPE_WAIT, 1,
                                       4096, 4096, 0, &security));
        LocalFree(security.lpSecurityDescriptor);
        if (!m_pipe)
            qFatal("The pipe can't be created");
    }

    // Answers the first request, returns what came. Stops after a client that sent nothing, unless `waits`.
    QByteArray serve(bool waits)
    {
        do {
            ConnectNamedPipe(m_pipe.get(), nullptr);
            char buffer[4096];
            DWORD count = 0;
            if (ReadFile(m_pipe.get(), buffer, sizeof buffer, &count, nullptr)) {
                const QByteArray request(buffer, count);
                ImpersonateNamedPipeClient(m_pipe.get());
                winrt::handle token;
                OpenThreadToken(GetCurrentThread(), TOKEN_QUERY, TRUE, token.put());
                RevertToSelf();
                GetTokenInformation(token.get(), TokenImpersonationLevel, &level, sizeof level, &count);
                const QByteArray answer = "HTTP/1.0 200 OK\r\nContent-Length: 29\r\n\r\n{\"shutdown_delay_seconds\":15}\n";
                WriteFile(m_pipe.get(), answer.constData(), DWORD(answer.size()), &count, nullptr);
                FlushFileBuffers(m_pipe.get());
                return request;
            }
            DisconnectNamedPipe(m_pipe.get());
        } while (waits);
        return {};
    }

    const QString name = uR"(\\.\pipe\ha-computer-link-test-)"_s + QUuid::createUuid().toString(QUuid::Id128);
    SECURITY_IMPERSONATION_LEVEL level = SecurityAnonymous;

private:
    winrt::file_handle m_pipe;
};
}

class TestWindows : public QObject
{
    Q_OBJECT

private Q_SLOTS:
    void init()
    {
        m_daemon.reset();
        m_daemon = std::make_unique<FakeDaemon>(socketPath());
        m_daemon->responses = {{u"GET /v1/settings"_s, {200, R"({"shutdown_delay_seconds":15})"}},
                               {u"DELETE /v1/shutdown"_s, {204, {}}}};
        journal.clear();
    }

    void cleanupTestCase() { m_daemon.reset(); }

    // The pipe of the service

    void sendsNothingToAForeignPipe()
    {
        if (!isElevated())
            QSKIP("Only an administrator can give the pipe another owner");
        NativeService service(Administrators);
        auto received = std::async(std::launch::async, [&service] { return service.serve(false); });
        AgentClient client(service.name);
        int status = -1;
        client.loadSettings([&status](const AgentClient::Reply &reply) { status = reply.status; });
        QTRY_COMPARE(status, 0);
        QCOMPARE(received.get(), QByteArray());
    }

    void waitsForABusyPipe()
    {
        NativeService service(ownUser());
        winrt::file_handle other = openPipe(service.name);
        QVERIFY(bool(other));
        AgentClient client(service.name);
        AgentClient::Reply answer{-1, {}};
        client.loadSettings([&answer](const AgentClient::Reply &reply) { answer = reply; });
        QTest::qWait(300);
        QCOMPARE(answer.status, -1);
        auto received = std::async(std::launch::async, [&service] { return service.serve(true); });
        other.close();
        QTRY_COMPARE(answer.status, 200);
        QCOMPARE(answer.body[u"shutdown_delay_seconds"].toInt(), 15);
        QVERIFY(received.get().startsWith("GET /v1/settings HTTP/1.0\r\n"));
        QCOMPARE(service.level, SecurityIdentification);
    }

    void requestTimesOut()
    {
        AgentClient client(socketPath());
        m_daemon->responses[u"GET /v1/settings"_s] = {0, {}};
        int status = -1;
        client.loadSettings([&status](const AgentClient::Reply &reply) { status = reply.status; }, 200ms);
        QTRY_COMPARE(status, 0);
    }

    void restartIntoDoesNotElevate()
    {
        AgentClient client(socketPath());
        m_daemon->responses[u"POST /v1/restart-into"_s] = {403, apiError("forbidden")};
        AgentClient::Reply answer{-1, {}};
        client.restartInto(QString(64, u'a'), [&answer](const AgentClient::Reply &reply) { answer = reply; });
        QTRY_COMPARE(answer.status, 403);
        QCOMPARE(answer.body[u"error"][u"code"].toString(), u"forbidden"_s);
    }

    void countdownEndsWithTheService()
    {
        AgentClient client(socketPath());
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        m_daemon->setStatus(pending(60, u"reboot"_s));
        QTRY_VERIFY(client.isRestart());
        m_daemon->stop();
        QTRY_VERIFY(!client.isConnected());
        QVERIFY(!client.shutdownAt().isValid());
        QVERIFY(!client.isRestart());
    }

    void destroyedWithOpenStreams()
    {
        auto client = std::make_unique<AgentClient>(socketPath());
        client->connectToAgent();
        client->followNotifications();
        QTRY_COMPARE(m_daemon->notificationStreams(), 1);
        const auto replies = client->findChildren<QNetworkReply *>();
        QCOMPARE(replies.size(), 2);
        int finished = 0;
        for (const QNetworkReply *reply : replies)
            connect(reply, &QNetworkReply::finished, this, [&finished] { ++finished; });
        client.reset();
        QTest::qWait(50);
        QCOMPARE(finished, 0);
    }

    void talksToTheRealService()
    {
        const QString program = qEnvironmentVariable("HA_COMPUTER_LINK_DAEMON");
        if (program.isEmpty())
            QSKIP("HA_COMPUTER_LINK_DAEMON isn't set");
        const QTemporaryDir directory;
        const QString pipe = socketPath() + u"-daemon"_s;
        QProcess daemon;
        daemon.setProcessChannelMode(QProcess::ForwardedChannels);
        daemon.start(program, {u"--dry-run"_s, u"--state-dir"_s, directory.filePath(u"state"_s), u"--socket"_s, pipe});
        QVERIFY(daemon.waitForStarted());
        const auto stop = qScopeGuard([&daemon] {
            daemon.kill();
            daemon.waitForFinished();
        });
        AgentClient client(pipe);
        client.connectToAgent();
        client.followNotifications();
        QTRY_VERIFY(client.isConnected());
        QCOMPARE(client.status()[u"home_assistant"][u"state"].toString(), u"not_paired"_s);
        AgentClient::Reply answer;
        const auto done = [&answer](const AgentClient::Reply &reply) { answer = reply; };
        client.changeSettings({{u"shutdown_delay_seconds"_s, 30}}, done);
        QTRY_COMPARE(answer.status, 200);
        QCOMPARE(answer.body, (QJsonObject{{u"shutdown_delay_seconds"_s, 30}, {u"restart_delay_seconds"_s, 15},
                                           {u"restart_into_delay_seconds"_s, 15}, {u"allow_notifications"_s, true},
                                           {u"boot_entries"_s, QJsonObject{}}}));
        client.changeSettings({{u"shutdown_delay_seconds"_s, 1}}, done);
        QTRY_COMPARE(answer.status, 422);
        QCOMPARE(answer.body[u"error"][u"code"].toString(), u"invalid_delay"_s);
        client.unpair(done);
        QTRY_COMPARE(answer.status, 204);
        QVERIFY(client.isConnected());
    }

    // The request pipe

    void helperGetsTheRequest()
    {
        if (!isElevated())
            QSKIP("The client has to be an administrator");
        std::future<QByteArray> received;
        const AdminAnswer answer = sendAdminRequest(
            "POST", u"/v1/pairing"_s, R"({"url":"https:\/\/ha.example.com","code":"1234-5678"})",
            [&received](const QString &id, const QString &sid) {
                if (id.size() != 32 || sid != ownUser())
                    return DWORD(ERROR_INVALID_PARAMETER);
                received = std::async(std::launch::async, talk, id, "{ \"ready\" : true }\n",
                                      R"({ "status": 422, "body": {"error":{"code":"invalid_code"}} })" "\n", true);
                return DWORD(ERROR_SUCCESS);
            },
            newEvent());
        QCOMPARE(answer.outcome, AdminAnswer::Answered);
        QCOMPARE(answer.status, 422);
        QCOMPARE(answer.body[u"error"][u"code"].toString(), u"invalid_code"_s);
        const QByteArray line = received.get();
        QVERIFY(line.endsWith('\n'));
        const QJsonObject sent = QJsonDocument::fromJson(line).object();
        QCOMPARE(sent[u"method"].toString(), u"POST"_s);
        QCOMPARE(sent[u"path"].toString(), u"/v1/pairing"_s);
        QCOMPARE(sent[u"body"][u"code"].toString(), u"1234-5678"_s);
    }

    void foreignClientsGetNothing_data()
    {
        QTest::addColumn<QByteArray>("hello");
        QTest::addColumn<bool>("elevated");
        QTest::newRow("not an administrator") << Hello << false;
        QTest::newRow("wrong line") << QByteArray("hello\n") << true;
        QTest::newRow("not ready") << QByteArray("{\"ready\":false}\n") << true;
        QTest::newRow("too long") << QByteArray(3000, 'x') << true;
        QTest::newRow("silent") << QByteArray() << true;
    }

    void foreignClientsGetNothing()
    {
        QFETCH(const QByteArray, hello);
        QFETCH(const bool, elevated);
        if (!isElevated())
            QSKIP("The second client has to be an administrator");
        QByteArray foreign = "not run";
        std::future<QByteArray> received;
        const AdminAnswer answer = request([&](const QString &id, const QString &) {
            foreign = std::async(std::launch::async, talk, id, hello, QByteArray(), elevated).get();
            received = std::async(std::launch::async, talk, id, Hello, "{\"status\":204,\"body\":null}\n", true);
            return DWORD(ERROR_SUCCESS);
        });
        QCOMPARE(foreign, QByteArray());
        QCOMPARE(answer.outcome, AdminAnswer::Answered);
        QCOMPARE(answer.status, 204);
        QCOMPARE(received.get(), QByteArray("{\"body\":null,\"method\":\"DELETE\",\"path\":\"/v1/pairing\"}\n"));
    }

    void requestEnds_data()
    {
        QTest::addColumn<int>("error");
        QTest::addColumn<int>("outcome");
        QTest::newRow("dismissed") << int(ERROR_CANCELLED) << int(AdminAnswer::Refused);
        QTest::newRow("no helper") << int(ERROR_FILE_NOT_FOUND) << int(AdminAnswer::Failed);
        QTest::newRow("nobody connects") << int(ERROR_SUCCESS) << int(AdminAnswer::Failed);
    }

    void requestEnds()
    {
        QFETCH(const int, error);
        QElapsedTimer time;
        time.start();
        const AdminAnswer answer = request(
            [error](const QString &, const QString &) {
                Sleep(500); // longer than the patience, which begins only after this
                return DWORD(error);
            },
            200ms);
        QTEST(int(answer.outcome), "outcome");
        QVERIFY(time.durationElapsed() >= (error == ERROR_SUCCESS ? 650ms : 450ms));
        QVERIFY(time.durationElapsed() < 5s);
    }

    void helperWithoutAnAnswer()
    {
        if (!isElevated())
            QSKIP("The client has to be an administrator");
        for (const QByteArray &line : {QByteArray(), QByteArray("broken\n")}) {
            std::future<QByteArray> received;
            const AdminAnswer answer = request([&](const QString &id, const QString &) {
                received = std::async(std::launch::async, talk, id, Hello, line, true);
                return DWORD(ERROR_SUCCESS);
            });
            QCOMPARE(answer.outcome, AdminAnswer::Failed);
            QVERIFY(received.get().contains("DELETE"));
        }
    }

    void requestIsAborted()
    {
        const std::shared_ptr<void> cancel = newEvent();
        auto answer = std::async(std::launch::async, [cancel] {
            return sendAdminRequest("DELETE", u"/v1/pairing"_s, {},
                                    [](const QString &, const QString &) { return DWORD(ERROR_SUCCESS); }, cancel);
        });
        QTest::qWait(100);
        SetEvent(cancel.get());
        QCOMPARE(answer.wait_for(2s), std::future_status::ready);
        QCOMPARE(answer.get().outcome, AdminAnswer::Failed);
    }

    // The real way with `runas`. Its answers come from fake_helper.cpp.
    void windowUsesTheHelper()
    {
        if (!allowsSystemTests())
            QSKIP("Only in CI");
        const QByteArray forbidden = apiError("forbidden");
        m_daemon->responses[u"PATCH /v1/settings"_s] = {403, forbidden};
        m_daemon->responses[u"POST /v1/pairing"_s] = {403, forbidden};
        m_daemon->responses[u"DELETE /v1/pairing"_s] = {403, forbidden};
        Fixture app;
        app.window.present();
        auto *delay = app.window.findChild<QSpinBox *>();
        QTRY_VERIFY(delay->isEnabled());
        delay->setValue(30);
        button(&app.window, u"Save"_s)->click();
        QVERIFY(shows(&app.window, u"Waiting for authorization"_s));
        QTRY_VERIFY_WITH_TIMEOUT(shows(&app.window, u"Saved."_s), 20s);

        button(&app.window, u"Pair again…"_s)->click();
        submitPairing(app.window, Url, u"12345678"_s);
        QTRY_VERIFY_WITH_TIMEOUT(shows(pairingDialog(app.window), u"The service didn't respond."_s), 20s);
        pairingDialog(app.window)->close();

        QTimer::singleShot(100, &app.window, [&app] {
            button(app.window.findChild<QMessageBox *>(), u"Disconnect"_s)->click();
        });
        button(&app.window, u"Disconnect…"_s)->click();
        QTRY_VERIFY_WITH_TIMEOUT(shows(&app.window, u"didn't start or didn't answer"_s), 20s);
        QVERIFY(button(&app.window, u"Pair again…"_s)->isEnabled());
    }

    // The window

    void unlockingIsNotOffered()
    {
        Fixture app;
        app.window.present();
        app.window.findChild<QTabWidget *>()->setCurrentIndex(1);
        QCOMPARE(currentTab(&app.window), u"Power"_s);
        const auto *allow = checkBox(&app.window, u"unlock"_s);
        QVERIFY(!allow->isVisible());
        auto *delay = app.window.findChild<QSpinBox *>();
        QTRY_VERIFY(delay->isEnabled());
        QVERIFY(!allow->isVisible());
        delay->setValue(30);
        journal.clear();
        m_daemon->responses[u"PATCH /v1/settings"_s] = {200, R"({"shutdown_delay_seconds":30})"};
        button(&app.window, u"Save"_s)->click();
        QTRY_COMPARE(journal, QStringList{u"PATCH /v1/settings {\"shutdown_delay_seconds\":30}"_s});
        screenshot(&app.window, u"power"_s);
    }

    // The service

    void disablingCancelsBeforeAndAfterThePrompt()
    {
        if (!allowsSystemTests())
            QSKIP("Only in CI");
        AgentClient client(socketPath());
        ServiceControl service(&client);
        QSignalSpy changed(&service, &ServiceControl::changed);
        QTRY_VERIFY(!changed.isEmpty());
        QCOMPARE(service.info().state, State::NotInstalled);
        ServiceResult result;
        bool done = false;
        service.disable([&](const ServiceResult &ended) {
            result = ended;
            done = true;
        });
        QTRY_VERIFY_WITH_TIMEOUT(done, 20s);
        const QString cancel = u"DELETE /v1/shutdown"_s;
        QTRY_COMPARE(journal, (QStringList{cancel, cancel}));
        QCOMPARE(result.outcome, ServiceResult::Done); // what isn't installed is as good as disabled
    }

    void helperControlsTheService_data()
    {
        using Operation = void (ServiceControl::*)(const ServiceControl::Callback &);
        QTest::addColumn<Operation>("operation");
        QTest::addColumn<int>("outcome"); // of a service that isn't installed
        QTest::addColumn<bool>("reason"); // from the exit code
        QTest::newRow("enable") << &ServiceControl::enable << int(ServiceResult::Failed) << false;
        QTest::newRow("disable") << &ServiceControl::disable << int(ServiceResult::Done) << false;
        QTest::newRow("restart") << &ServiceControl::restart << int(ServiceResult::Failed) << true;
    }

    // What the real helper does is tested in daemon.yml.
    void helperControlsTheService()
    {
        if (!allowsSystemTests())
            QSKIP("Only in CI");
        using Operation = void (ServiceControl::*)(const ServiceControl::Callback &);
        QFETCH(const Operation, operation);
        QFile written(QCoreApplication::applicationDirPath() + u"/ha-computer-linkd.exe.operation"_s);
        written.remove();
        AgentClient client(socketPath());
        ServiceControl service(&client);
        ServiceResult result;
        bool done = false;
        (service.*operation)([&](const ServiceResult &ended) {
            result = ended;
            done = true;
        });
        QTRY_VERIFY_WITH_TIMEOUT(done, 20s);
        QTEST(int(result.outcome), "outcome");
        QCOMPARE(result.message.contains(u"Not installed"_s), result.outcome == ServiceResult::Failed);
        QTEST(result.message.endsWith(qt_error_string(ERROR_ACCESS_DENIED)), "reason");
        QVERIFY(written.open(QIODevice::ReadOnly));
        QCOMPARE(QString::fromUtf8(written.readAll()), QString::fromUtf8(QTest::currentDataTag()));
    }

    void disablingStopsWhenCancelFails()
    {
        AgentClient client(socketPath());
        ServiceControl service(&client);
        client.connectToAgent();
        QTRY_VERIFY(client.isConnected());
        m_daemon->setStatus(pending(60));
        QTRY_VERIFY(client.shutdownAt().isValid());
        m_daemon->responses[u"DELETE /v1/shutdown"_s] = {500, apiError("internal")};
        QString message;
        service.disable([&message](const ServiceResult &result) { message = result.message; });
        QTRY_COMPARE(message, Texts::cancelFailed(false));
    }

    void serviceStates_data()
    {
        QTest::addColumn<ServiceInfo>("info");
        QTest::addColumn<ServiceAction>("action");
        QTest::addColumn<bool>("inUse");
        QTest::addColumn<QString>("text");
        using enum ServiceAction;
        QTest::newRow("unknown") << ServiceInfo{} << None << true << u"Unknown"_s;
        QTest::newRow("missing") << ServiceInfo{State::NotInstalled} << None << false << u"Not installed"_s;
        QTest::newRow("disabled") << ServiceInfo{State::Stopped, Start::Disabled, 1067} << Enable << false
                                  << u"Disabled"_s;
        QTest::newRow("manual") << ServiceInfo{State::Stopped, Start::Manual} << Enable << false << u"Disabled"_s;
        QTest::newRow("stopped") << ServiceInfo{State::Stopped} << Enable << true << u"Stopped"_s;
        QTest::newRow("crashed") << ServiceInfo{State::Stopped, Start::Automatic, 1067} << Restart << true
                                 << u"crashed"_s;
        QTest::newRow("failed") << ServiceInfo{State::Stopped, Start::Automatic, 3} << Restart << true << u"code 3"_s;
        QTest::newRow("running") << ServiceInfo{State::Running} << Disable << true << u"doesn't respond"_s;
        QTest::newRow("not at boot") << ServiceInfo{State::Running, Start::Manual} << Enable << true << u"won't start"_s;
        QTest::newRow("starting") << ServiceInfo{State::Starting} << Disable << true << u"Starting"_s;
        QTest::newRow("stopping") << ServiceInfo{State::Stopping} << None << true << u"Stopping"_s;
    }

    void serviceStates()
    {
        QFETCH(const ServiceInfo, info);
        QFETCH(const QString, text);
        const ServiceView view = Texts::service(info, false);
        QTEST(view.action, "action");
        QCOMPARE(view.untilRestart, text == u"won't start"_s);
        QTEST(info.inUse(), "inUse");
        QVERIFY2(view.text.contains(text), qPrintable(view.text));
    }

    // The style of Windows 10 is also there on 11.
    void tabLabelsAreWhole_data()
    {
        QTest::addColumn<qreal>("scale");
        for (const qreal scale : {1.0, 1.25, 1.5, 2.0})
            QTest::addRow("%g", scale) << scale;
    }

    void tabLabelsAreWhole()
    {
        QFETCH(const qreal, scale);
        const auto reset = qScopeGuard([usual = QApplication::style()->name()] { QApplication::setStyle(usual); });
        QVERIFY(QApplication::setStyle(u"windowsvista"_s));
        // The offscreen platform has no fonts on Windows.
        const int font = QFontDatabase::addApplicationFont(qEnvironmentVariable("SystemRoot") + u"/Fonts/segoeui.ttf"_s);
        QVERIFY(font >= 0);
        const auto removeFont = qScopeGuard([font] { QFontDatabase::removeApplicationFont(font); });
        const Fixture app;
        auto *bar = app.window.findChild<QTabWidget *>()->tabBar();
        bar->setFont(QFont(u"Segoe UI"_s, 9));

        QStyleOptionTab option;
        option.initFrom(bar);
        option.rect = QRect({}, bar->tabRect(0).size());
        option.rect.setWidth(200);
        option.text = u"O programie"_s;
        option.palette.setColor(QPalette::WindowText, Qt::black);
        const auto textRows = [&](QStyle::State state) {
            option.state = QStyle::State_Enabled | state;
            QImage image((QSizeF(option.rect.size()) * scale).toSize(), QImage::Format_RGB32);
            image.setDevicePixelRatio(scale);
            image.fill(Qt::white);
            QPainter painter(&image);
            painter.setFont(bar->font());
            bar->style()->drawControl(QStyle::CE_TabBarTabLabel, &option, &painter, bar);
            painter.end();
            int rows = 0;
            for (int y = 0; y < image.height(); ++y) {
                const auto *line = reinterpret_cast<const QRgb *>(image.constScanLine(y));
                rows += std::any_of(line, line + image.width(), [](QRgb pixel) { return pixel != qRgb(255, 255, 255); });
            }
            return rows;
        };
        const int selected = textRows(QStyle::State_Selected);
        QVERIFY(selected > 0);
        QCOMPARE(textRows(QStyle::State_None), selected);
    }

    // Notifications

    void toastTexts()
    {
        using enum DesktopNotification::Urgency;
        const auto parse = [](const QString &xml) {
            winrt::Windows::Data::Xml::Dom::XmlDocument document;
            document.LoadXml(winrt::hstring(xml.toStdWString()));
            return document;
        };
        const auto value = [](const auto &document, const wchar_t *path) {
            const auto node = document.SelectSingleNode(path);
            return node ? QString::fromStdWString(std::wstring(node.InnerText())) : u"missing"_s;
        };
        const QString text = u"<b>bold</b> & \"quoted\"\nsecond line \U0001F6AA"_s;
        const auto toast = parse(toastXml(u"id"_s, u"{title}"_s, text + QChar(1) + QChar(0xd800), Normal,
                                          {u"Open & <close>"_s, u"Other"_s}));
        QCOMPARE(value(toast, L"//text[1]"), u"\u2060{title}"_s);
        QCOMPARE(value(toast, L"//text[2]"), text);
        QCOMPARE(value(toast, L"/toast/@launch"), u"id;click"_s);
        QCOMPARE(value(toast, L"/toast/@scenario"), u"missing"_s);
        QCOMPARE(value(toast, L"//action[1]/@content"), u"Open & <close>"_s);
        QCOMPARE(value(toast, L"//action[2]/@arguments"), u"id;1"_s);
        QCOMPARE(value(toast, L"//action[3]"), u"missing"_s);

        // A reminder without a button would disappear by itself.
        const auto critical = parse(toastXml(u"id"_s, {}, {}, Critical, {}));
        QCOMPARE(value(critical, L"/toast/@scenario"), u"reminder"_s);
        QCOMPARE(value(critical, L"//action/@arguments"), u"dismiss"_s);
        QCOMPARE(value(parse(toastXml(u"id"_s, {}, {}, Low, {})), L"//audio/@silent"), u"true"_s);
    }

    void toastFitsTheLimit_data()
    {
        QTest::addColumn<QString>("title");
        QTest::addColumn<QString>("text");
        QTest::addColumn<QString>("button");
        const QString title(200, u'T');
        const QString button(100, u'B');
        QTest::newRow("latin") << title << QString(2000, u'x') << button;
        QTest::newRow("chinese") << title << QString(2000, QChar(0x4e2d)) << button;
        QTest::newRow("emoji") << title << u"\U0001F6AA"_s.repeated(2000) << button;
        QTest::newRow("emoji, odd") << title << u'x' + u"\U0001F6AA"_s.repeated(2000) << button;
        QTest::newRow("escaped") << title << QString(2000, u'"') << button;
        QTest::newRow("all escaped") << QString(200, u'"') << QString(2000, u'"') << QString(100, u'"');
    }

    void toastFitsTheLimit()
    {
        QFETCH(const QString, title);
        QFETCH(const QString, text);
        QFETCH(const QString, button);
        const QString xml = toastXml(QString(32, u'0'), title, text, DesktopNotification::Urgency::Critical,
                                     {button, button, button});
        QVERIFY(xml.size() * 2 <= 5000);
        QVERIFY(xml.toUtf8().size() <= 5000);
        winrt::Windows::Data::Xml::Dom::XmlDocument document;
        document.LoadXml(winrt::hstring(xml.toStdWString()));
        const QString shown =
            QString::fromStdWString(std::wstring(document.SelectSingleNode(L"//text[2]").InnerText()));
        QVERIFY(shown.endsWith(u'…'));
        QVERIFY(shown.size() > 100); // no shorter than necessary
        QVERIFY(text.startsWith(shown.chopped(1)));
        QVERIFY(!shown.chopped(1).back().isHighSurrogate());
    }

    void notificationsGoWhenTheProgramQuits()
    {
        DesktopNotification::prepare();
        auto *notification = new DesktopNotification(DesktopNotification::Kind::CancelFailed, u"Title"_s, u"Text"_s);
        QSignalSpy closed(notification, &DesktopNotification::closed);
        notification->show();
        QTimer::singleShot(0, qApp, &QCoreApplication::quit);
        QApplication::exec();
        QCOMPARE(closed.count(), 1);
    }

    // Whether Windows shows anything depends on the registration by the installer, but nothing may break without it.
    void notificationClosesOnce()
    {
        auto *notification = new DesktopNotification(DesktopNotification::Kind::FromHomeAssistant, u"Title"_s, u"Text"_s);
        QPointer<DesktopNotification> guard(notification);
        QSignalSpy closed(notification, &DesktopNotification::closed);
        notification->show();
        notification->close();
        notification->close();
        QCOMPARE(closed.count(), 1);
        QTRY_VERIFY(!guard);
    }

    // The program itself

    void secondLaunchEnds()
    {
        // The program would only bring up the window of the other instance and end.
        if (winrt::handle(OpenMutexW(SYNCHRONIZE, FALSE, L"Local\\" APP_ID)))
            QSKIP("HA Computer Link is already running in this session");
        qputenv("HA_COMPUTER_LINK_SOCKET", socketPath().toUtf8());
        QProcess first;
        first.setProcessChannelMode(QProcess::ForwardedChannels);
        first.start(QStringLiteral(TRAY_BINARY), QStringList());
        QTRY_VERIFY(m_daemon->streams() == 1 || first.state() == QProcess::NotRunning);
        QCOMPARE(first.state(), QProcess::Running);
        for (const QStringList &arguments : {QStringList(), QStringList{u"--background"_s}}) {
            QProcess second;
            second.start(QStringLiteral(TRAY_BINARY), arguments);
            QVERIFY(second.waitForFinished());
            QCOMPARE(second.exitCode(), 0);
        }
        QCOMPARE(first.state(), QProcess::Running);
        first.kill();
        QVERIFY(first.waitForFinished());
    }

    // What Windows shows about the program, e.g. in the list of startup apps.
    void versionInformation()
    {
        const std::wstring program = QDir::toNativeSeparators(QStringLiteral(TRAY_BINARY)).toStdWString();
        std::vector<std::byte> data(GetFileVersionInfoSizeW(program.c_str(), nullptr));
        QVERIFY(!data.empty());
        QVERIFY(GetFileVersionInfoW(program.c_str(), 0, DWORD(data.size()), data.data()));
        const auto query = [&data](const QString &name, UINT *size) {
            void *value = nullptr;
            return VerQueryValueW(data.data(), name.toStdWString().c_str(), &value, size) ? value : nullptr;
        };

        UINT size = 0;
        const auto *language = static_cast<const WORD *>(query(uR"(\VarFileInfo\Translation)"_s, &size));
        QVERIFY(language);
        QCOMPARE(size, 4U);
        const QString block = uR"(\StringFileInfo\%1%2\)"_s.arg(language[0], 4, 16, QChar(u'0'))
                                  .arg(language[1], 4, 16, QChar(u'0'));
        const QString version = QStringLiteral(APP_VERSION);
        const QMap<QString, QString> expected{{u"CompanyName"_s, u"Marcin Macierzanka"_s},
                                              {u"FileDescription"_s, u"HA Computer Link"_s},
                                              {u"FileVersion"_s, version},
                                              {u"OriginalFilename"_s, u"ha-computer-link-tray.exe"_s},
                                              {u"ProductName"_s, u"HA Computer Link"_s},
                                              {u"ProductVersion"_s, version}};
        for (auto field = expected.begin(); field != expected.end(); ++field) {
            const auto *text = static_cast<const wchar_t *>(query(block + field.key(), &size));
            QVERIFY2(text, qPrintable(field.key()));
            QCOMPARE(QString::fromWCharArray(text), field.value());
        }

        const auto *fixed = static_cast<const VS_FIXEDFILEINFO *>(query(uR"(\)"_s, &size));
        QVERIFY(fixed);
        const QVersionNumber number = QVersionNumber::fromString(version);
        const DWORD high = MAKELONG(number.minorVersion(), number.majorVersion());
        const DWORD low = MAKELONG(0, number.microVersion());
        QCOMPARE(fixed->dwFileVersionMS, high);
        QCOMPARE(fixed->dwFileVersionLS, low);
        QCOMPARE(fixed->dwProductVersionMS, high);
        QCOMPARE(fixed->dwProductVersionLS, low);
    }

    void backgroundNeedsTheService()
    {
        if (!allowsSystemTests())
            QSKIP("Only where the service isn't installed");
        for (const QString &argument : {u"--background"_s, u"-Embedding"_s}) {
            QProcess tray;
            tray.start(QStringLiteral(TRAY_BINARY), {argument});
            QVERIFY(tray.waitForFinished());
            QCOMPARE(tray.exitCode(), 0);
        }
    }

private:
    std::unique_ptr<FakeDaemon> m_daemon;
};

int main(int argc, char *argv[])
{
    setvbuf(stdout, nullptr, _IONBF, 0); // a crash would lose the results
    qputenv("QT_QPA_PLATFORM", "offscreen");
    QApplication app(argc, argv);
    QApplication::setQuitOnLastWindowClosed(false);
    TestWindows test;
    return QTest::qExec(&test, argc, argv);
}

#include "test_windows.moc"
