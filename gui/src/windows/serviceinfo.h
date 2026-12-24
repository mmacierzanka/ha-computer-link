#pragma once

#include <QString>

// State of the service ha-computer-linkd as the Service Control Manager reports it.
struct ServiceInfo {
    static constexpr bool HoldsCountdown = true;
    static constexpr bool CanUnlock = false;
    static constexpr bool ReportsWakeOnLan = false;

    enum class State { Unknown, NotInstalled, Stopped, Starting, Running, Stopping };
    enum class Start { Automatic, Manual, Disabled };

    State state = State::Unknown;
    Start start = Start::Automatic;
    quint32 exitCode = 0; // of a stopped service, 0 also when it hasn't run yet

    // Neither started with the computer nor running means not in use. When Windows doesn't tell, assume that it is.
    bool inUse() const;
    bool stopped() const;

    bool operator==(const ServiceInfo &) const = default;
};
