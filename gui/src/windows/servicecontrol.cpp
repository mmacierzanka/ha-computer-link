#include "servicecontrol.h"

#include "agentclient.h"
#include "elevation.h"
#include "texts.h"

#include <QDateTime>
#include <QDeadlineTimer>
#include <QFuture>
#include <QPromise>
#include <QTimer>

#include <winrt/base.h>

#include <winsvc.h>

#include <thread>

using namespace Qt::StringLiterals;
using namespace std::chrono_literals;

using State = ServiceInfo::State;
using Start = ServiceInfo::Start;

namespace
{
constexpr auto Service = L"ha-computer-linkd";

struct ServiceHandleTraits {
    using type = SC_HANDLE;
    static void close(type value) noexcept { CloseServiceHandle(value); }
    static constexpr type invalid() noexcept { return nullptr; }
};
using ServiceHandle = winrt::handle_type<ServiceHandleTraits>;

State toState(DWORD state)
{
    switch (state) {
    case SERVICE_STOPPED:
        return State::Stopped;
    case SERVICE_START_PENDING:
        return State::Starting;
    case SERVICE_STOP_PENDING:
        return State::Stopping;
    default:
        return State::Running;
    }
}

ServiceInfo readInfo()
{
    const ServiceHandle manager(OpenSCManagerW(nullptr, nullptr, SC_MANAGER_CONNECT));
    const ServiceHandle service(
        manager ? OpenServiceW(manager.get(), Service, SERVICE_QUERY_STATUS | SERVICE_QUERY_CONFIG) : nullptr);
    if (!service)
        return {.state = GetLastError() == ERROR_SERVICE_DOES_NOT_EXIST ? State::NotInstalled : State::Unknown};
    SERVICE_STATUS status;
    alignas(QUERY_SERVICE_CONFIGW) BYTE buffer[8 * 1024]; // the longest that Windows returns
    auto *config = reinterpret_cast<QUERY_SERVICE_CONFIGW *>(buffer);
    DWORD size = 0;
    if (!QueryServiceStatus(service.get(), &status) || !QueryServiceConfigW(service.get(), config, sizeof buffer, &size))
        return {};
    ServiceInfo info{.state = toState(status.dwCurrentState)};
    if (config->dwStartType == SERVICE_DISABLED)
        info.start = Start::Disabled;
    else if (config->dwStartType != SERVICE_AUTO_START)
        info.start = Start::Manual;
    if (info.state == State::Stopped && status.dwWin32ExitCode != ERROR_SERVICE_NEVER_STARTED)
        info.exitCode = status.dwWin32ExitCode == ERROR_SERVICE_SPECIFIC_ERROR ? status.dwServiceSpecificExitCode
                                                                               : status.dwWin32ExitCode;
    return info;
}

// Several commands of sc.exe for one UAC prompt. Everything by its full path, because a user can change the environment
// that an elevated program gets.
QString commandLine(const QStringList &commands)
{
    QStringList calls;
    for (const QString &command : commands)
        calls << uR"("%1\sc.exe" %2)"_s.arg(systemDirectory(), command);
    return uR"(/d /s /c "%1")"_s.arg(calls.join(u" & "));
}
}

bool ServiceInfo::inUse() const
{
    return !stopped() || (state == State::Stopped && start == Start::Automatic);
}

bool ServiceInfo::stopped() const
{
    return state == State::Stopped || state == State::NotInstalled;
}

class ServiceControl::Private : public QObject
{
public:
    Private(AgentClient *client, ServiceControl *control);

    const ServiceInfo &info() const { return m_info; }

    void enable(const Callback &done);
    void disable(const Callback &done);
    void restart(const Callback &done);

private:
    using Check = std::function<bool(const ServiceInfo &)>;

    void refresh();
    // Runs the commands as administrator and waits until the service is as `reached` wants it.
    void run(const QStringList &commands, const std::function<void()> &authorized, const Check &reached,
             const Callback &done);
    void waitFor(const Check &reached, QDeadlineTimer deadline, const Callback &done);
    void cancelShutdown(const Callback &done);

    AgentClient *const m_client;
    ServiceControl *const m_control;
    QTimer m_refresh;
    ServiceInfo m_info;
    bool m_known = false;
};

ServiceControl::Private::Private(AgentClient *client, ServiceControl *control)
    : m_client(client)
    , m_control(control)
{
    connect(&m_refresh, &QTimer::timeout, this, &Private::refresh);
    connect(client, &AgentClient::changed, this, [this] { m_refresh.start(0ms); }); // the service may have ended
    m_refresh.start(0ms);
}

void ServiceControl::Private::refresh()
{
    m_refresh.start(2s);
    const ServiceInfo info = readInfo();
    if (std::exchange(m_known, true) && info == m_info)
        return;
    m_info = info;
    if (info.state == State::Running)
        m_client->connectToAgent();
    Q_EMIT m_control->changed();
}

void ServiceControl::Private::run(const QStringList &commands, const std::function<void()> &authorized,
                                  const Check &reached, const Callback &done)
{
    QPromise<DWORD> launched;
    launched.future().then(this, [authorized](DWORD error) {
        if (error == ERROR_SUCCESS)
            authorized();
    });
    QPromise<DWORD> ended;
    ended.future().then(this, [this, reached, done](DWORD error) {
        if (error == ERROR_SUCCESS)
            waitFor(reached, QDeadlineTimer(30s), done);
        else if (error == ERROR_CANCELLED)
            done({ServiceResult::NotAuthorized, Texts::serviceNotAuthorized()});
        else
            done({ServiceResult::Failed, qt_error_string(int(error))});
    });
    std::thread([launched = std::move(launched), ended = std::move(ended), window = promptParent(),
                 arguments = commandLine(commands)]() mutable {
        launched.start();
        ended.start();
        winrt::handle process;
        const DWORD error = runElevated(systemDirectory() + u"\\cmd.exe"_s, arguments, window, process.put());
        launched.addResult(error);
        launched.finish();
        if (process)
            WaitForSingleObject(process.get(), INFINITE);
        ended.addResult(error);
        ended.finish();
    }).detach();
}

// By its state, because sc.exe doesn't wait for the service.
void ServiceControl::Private::waitFor(const Check &reached, QDeadlineTimer deadline, const Callback &done)
{
    refresh();
    if (reached(m_info)) {
        done({});
    } else if (deadline.hasExpired() || (m_info.state != State::Starting && m_info.state != State::Stopping)) {
        done({ServiceResult::Failed, m_client->shutdownAt().isValid()
                                         ? Texts::cancelFailed(m_client->isRestart())
                                         : ServiceControl::tr("The change didn't work. State of the service: %1")
                                               .arg(Texts::service(m_info, m_client->isConnected()).text)});
    } else {
        QTimer::singleShot(250ms, this, [this, reached, deadline, done] { waitFor(reached, deadline, done); });
    }
}

void ServiceControl::Private::enable(const Callback &done)
{
    run({u"config ha-computer-linkd start= auto"_s, u"start ha-computer-linkd"_s}, [] {},
        [](const ServiceInfo &info) { return info.state == State::Running && info.start == Start::Automatic; }, done);
}

void ServiceControl::Private::disable(const Callback &done)
{
    cancelShutdown([this, done](const ServiceResult &cancelled) {
        if (cancelled.outcome != ServiceResult::Done) {
            done(cancelled);
            return;
        }
        // Again after the prompt: Home Assistant may have scheduled one in the meantime. No matter how that ends, the
        // countdown ends with the service.
        run({u"config ha-computer-linkd start= disabled"_s, u"stop ha-computer-linkd"_s},
            [this] { m_client->cancelShutdown([](const AgentClient::Reply &) {}); },
            [](const ServiceInfo &info) { return info.stopped() && !info.inUse(); }, done);
    });
}

void ServiceControl::Private::restart(const Callback &done)
{
    // Only a service that has ended can be restarted, see Texts::service().
    run({u"start ha-computer-linkd"_s}, [] {},
        [](const ServiceInfo &info) { return info.state == State::Running; }, done);
}

void ServiceControl::Private::cancelShutdown(const Callback &done)
{
    m_client->cancelShutdown([this, done](const AgentClient::Reply &reply) {
        // A service that doesn't answer can still be disabled, unless we know that a shutdown is pending.
        if (!reply.ok() && m_client->shutdownAt().isValid())
            done({ServiceResult::Failed, Texts::cancelFailed(m_client->isRestart())});
        else
            done({});
    });
}

ServiceControl::ServiceControl(AgentClient *client, QObject *parent)
    : QObject(parent)
    , d(std::make_unique<Private>(client, this))
{
}

ServiceControl::~ServiceControl() = default;

const ServiceInfo &ServiceControl::info() const
{
    return d->info();
}

void ServiceControl::enable(const Callback &done)
{
    d->enable(done);
}

void ServiceControl::disable(const Callback &done)
{
    d->disable(done);
}

void ServiceControl::restart(const Callback &done)
{
    d->restart(done);
}
