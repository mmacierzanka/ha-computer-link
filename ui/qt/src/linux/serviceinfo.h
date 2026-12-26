#pragma once

#include <QString>

// Properties of ha-computer-linkd.service as systemd reports them. All empty when systemd can't be asked.
struct ServiceInfo {
    static constexpr bool HoldsCountdown = false; // systemd-logind does
    static constexpr bool CanUnlock = true;
    static constexpr bool ReportsWakeOnLan = true;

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
