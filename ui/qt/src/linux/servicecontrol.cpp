#include "servicecontrol.h"

#include "agentclient.h"
#include "texts.h"

#include <QDBusConnection>
#include <QDBusError>
#include <QDBusMessage>
#include <QDBusObjectPath>
#include <QDBusPendingCallWatcher>
#include <QDBusPendingReply>
#include <QDateTime>
#include <QTimer>
#include <QVariant>

#include <limits>

using namespace Qt::StringLiterals;

namespace
{
const QString Systemd = u"org.freedesktop.systemd1"_s;
const QString ManagerPath = u"/org/freedesktop/systemd1"_s;
const QString Manager = u"org.freedesktop.systemd1.Manager"_s;
const QString Properties = u"org.freedesktop.DBus.Properties"_s;
const QString Unit = u"ha-computer-linkd.service"_s;

void call(QObject *context, const QString &path, const QString &interface, const QString &method,
          const QVariantList &arguments, const std::function<void(const QDBusPendingCall &)> &done)
{
    QDBusMessage message = QDBusMessage::createMethodCall(Systemd, path, interface, method);
    message.setArguments(arguments);
    message.setInteractiveAuthorizationAllowed(true);
    // No timeout: systemd answers only after the user has typed the password.
    auto *watcher = new QDBusPendingCallWatcher(
        QDBusConnection::systemBus().asyncCall(message, std::numeric_limits<int>::max()), context);
    QObject::connect(watcher, &QDBusPendingCallWatcher::finished, context, [watcher, done] {
        watcher->deleteLater();
        done(*watcher);
    });
}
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
    struct Call {
        QString method;
        QVariantList arguments;
    };

    void refresh();
    void setInfo(const ServiceInfo &info);
    // Runs the calls one after another, stops at the first error.
    void run(const QList<Call> &calls, const Callback &done);
    void cancelShutdown(const Callback &done);

    AgentClient *const m_client;
    ServiceControl *const m_control;
    QTimer m_refresh;
    ServiceInfo m_info;
    QString m_unitPath;
};

bool ServiceInfo::inUse() const
{
    return unitFileState.startsWith(u"enabled") || !stopped();
}

bool ServiceInfo::stopped() const
{
    return activeState == u"inactive" || activeState == u"failed";
}

ServiceControl::Private::Private(AgentClient *client, ServiceControl *control)
    : m_client(client)
    , m_control(control)
{
    m_refresh.setSingleShot(true);
    m_refresh.setInterval(50); // Signals come in bursts.
    connect(&m_refresh, &QTimer::timeout, this, &Private::refresh);

    QDBusConnection bus = QDBusConnection::systemBus();
    bus.connect(Systemd, ManagerPath, Manager, u"UnitFilesChanged"_s, &m_refresh, SLOT(start()));
    bus.connect(Systemd, ManagerPath, Manager, u"Reloading"_s, &m_refresh, SLOT(start()));
    call(this, ManagerPath, Manager, u"Subscribe"_s, {}, [](const QDBusPendingCall &) {});
    refresh();
}

void ServiceControl::Private::refresh()
{
    call(this, ManagerPath, Manager, u"LoadUnit"_s, {Unit}, [this](const QDBusPendingCall &loaded) {
        const QDBusPendingReply<QDBusObjectPath> pathReply = loaded;
        if (pathReply.isError()) {
            setInfo({});
            return;
        }
        const QString path = pathReply.value().path();
        if (m_unitPath != path) {
            m_unitPath = path;
            QDBusConnection::systemBus().connect(Systemd, path, Properties, u"PropertiesChanged"_s, &m_refresh,
                                                 SLOT(start()));
        }
        call(this, path, Properties, u"GetAll"_s, {u"org.freedesktop.systemd1.Unit"_s},
             [this, path](const QDBusPendingCall &unitCall) {
                 const QVariantMap unit = QDBusPendingReply<QVariantMap>(unitCall).value();
                 call(this, path, Properties, u"GetAll"_s, {u"org.freedesktop.systemd1.Service"_s},
                      [this, unit](const QDBusPendingCall &serviceCall) {
                          const QVariantMap service = QDBusPendingReply<QVariantMap>(serviceCall).value();
                          setInfo({
                              .loadState = unit[u"LoadState"_s].toString(),
                              .activeState = unit[u"ActiveState"_s].toString(),
                              .subState = unit[u"SubState"_s].toString(),
                              .unitFileState = unit[u"UnitFileState"_s].toString(),
                              .result = service[u"Result"_s].toString(),
                              .exitStatus = service[u"ExecMainStatus"_s].toInt(),
                          });
                      });
             });
    });
}

void ServiceControl::Private::setInfo(const ServiceInfo &info)
{
    m_info = info;
    if (info.activeState == u"active")
        m_client->connectToAgent();
    Q_EMIT m_control->changed();
}

void ServiceControl::Private::run(const QList<Call> &calls, const Callback &done)
{
    if (calls.isEmpty()) {
        m_refresh.start();
        done({});
        return;
    }
    const Call &first = calls.first();
    call(this, ManagerPath, Manager, first.method, first.arguments, [this, calls, done](const QDBusPendingCall &reply) {
        if (reply.isError()) {
            m_refresh.start();
            const QDBusError error = reply.error();
            const bool refused = error.type() == QDBusError::AccessDenied
                || error.name() == u"org.freedesktop.DBus.Error.InteractiveAuthorizationRequired";
            done(refused ? ServiceResult{ServiceResult::NotAuthorized, Texts::serviceNotAuthorized()}
                         : ServiceResult{ServiceResult::Failed, error.message()});
        } else {
            run(calls.sliced(1), done);
        }
    });
}

// polkit: the authorization for *UnitFiles implies the other calls, so it has to come first.
void ServiceControl::Private::enable(const Callback &done)
{
    run({{u"EnableUnitFiles"_s, {QStringList{Unit}, false, false}},
         {u"Reload"_s, {}},
         {u"StartUnit"_s, {Unit, u"replace"_s}}},
        done);
}

void ServiceControl::Private::disable(const Callback &done)
{
    cancelShutdown([this, done](const ServiceResult &cancelled) {
        if (cancelled.outcome != ServiceResult::Done) {
            done(cancelled);
            return;
        }
        run({{u"DisableUnitFiles"_s, {QStringList{Unit}, false}}, {u"Reload"_s, {}}},
            [this, done](const ServiceResult &disabled) {
                if (disabled.outcome != ServiceResult::Done) {
                    done(disabled);
                    return;
                }
                // Again: Home Assistant may have scheduled one while the user was typing the password.
                cancelShutdown([this, done](const ServiceResult &cancelledAgain) {
                    if (cancelledAgain.outcome != ServiceResult::Done)
                        done(cancelledAgain);
                    else
                        run({{u"StopUnit"_s, {Unit, u"replace"_s}}}, done);
                });
            });
    });
}

void ServiceControl::Private::restart(const Callback &done)
{
    // ResetFailedUnit lifts the limit on frequent starts.
    run({{u"ResetFailedUnit"_s, {Unit}}, {u"RestartUnit"_s, {Unit, u"replace"_s}}}, done);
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
