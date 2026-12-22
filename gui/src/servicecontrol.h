#pragma once

#include <QDBusError>
#include <QObject>
#include <QTimer>
#include <QVariant>

#include <functional>

class AgentClient;

// Properties of ha-computer-linkd.service as systemd reports them. All empty when systemd can't be asked.
struct ServiceInfo {
    QString loadState;
    QString activeState;
    QString subState;
    QString unitFileState;
    QString result;
    int exitStatus = 0;

    // Neither enabled nor running means not in use. When systemd doesn't tell, assume that it is.
    bool inUse() const;
    bool stopped() const;
};

// Reads and changes the state of the system service over the systemd D-Bus API.
class ServiceControl : public QObject
{
    Q_OBJECT

public:
    // An invalid error means success.
    using Callback = std::function<void(const QDBusError &)>;

    explicit ServiceControl(AgentClient *client, QObject *parent = nullptr);

    const ServiceInfo &info() const { return m_info; }

    void enable(const Callback &done);
    // Cancels a pending shutdown first, because logind would carry it out without the service.
    void disable(const Callback &done);
    void restart(const Callback &done);

Q_SIGNALS:
    void changed();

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
    QTimer m_refresh;
    ServiceInfo m_info;
    QString m_unitPath;
};
