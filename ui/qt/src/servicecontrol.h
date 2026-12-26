#pragma once

// Each platform has its own, with at least inUse(), stopped(), HoldsCountdown (whether a pending shutdown ends with the
// service) and CanUnlock (whether it can unlock the screen). Only Texts::service() may look at the rest.
#include "serviceinfo.h"

#include <QObject>

#include <functional>
#include <memory>

class AgentClient;

struct ServiceResult {
    enum Outcome { Done, NotAuthorized, Failed };

    Outcome outcome = Done;
    QString message; // for the user, unless it is done
};

// Reads and changes the state of the system service. Implemented by each platform.
class ServiceControl : public QObject
{
    Q_OBJECT

public:
    using Callback = std::function<void(const ServiceResult &)>;

    explicit ServiceControl(AgentClient *client, QObject *parent = nullptr);
    ~ServiceControl() override;

    const ServiceInfo &info() const;

    // These may ask the user for an administrator's authorization.
    void enable(const Callback &done);
    // Cancels a pending shutdown first, because the system would carry it out without the service.
    void disable(const Callback &done);
    void restart(const Callback &done);

Q_SIGNALS:
    void changed();

private:
    class Private;
    const std::unique_ptr<Private> d;
};
