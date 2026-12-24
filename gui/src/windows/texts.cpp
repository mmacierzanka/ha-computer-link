#include "texts.h"

#include <windows.h>

using State = ServiceInfo::State;
using Start = ServiceInfo::Start;

ServiceView Texts::service(const ServiceInfo &info, bool connected)
{
    switch (info.state) {
    case State::Unknown:
        return {tr("Unknown. The system didn't report the state of the service."), ServiceAction::None};
    case State::NotInstalled:
        return {tr("Not installed. Install HA Computer Link again, this application only controls the service."),
                ServiceAction::None};
    case State::Stopped:
        if (info.start == Start::Disabled) // Windows wouldn't start it, no matter how it ended
            return {tr("Disabled"), ServiceAction::Enable};
        if (info.exitCode)
            return {tr("Failed: %1").arg(failure(info)), ServiceAction::Restart};
        return {info.start == Start::Automatic ? tr("Stopped") : tr("Disabled"), ServiceAction::Enable};
    case State::Stopping:
        return {tr("Stopping…"), ServiceAction::None};
    case State::Starting:
        return {tr("Starting…"), ServiceAction::Disable};
    case State::Running:
        break;
    }
    if (info.start != Start::Automatic)
        return {tr("Running, but it won't start with the computer"), ServiceAction::Enable};
    return {connected ? tr("Running") : tr("Running, but it doesn't respond. Trying to connect…"),
            ServiceAction::Disable};
}

QString Texts::failure(const ServiceInfo &info)
{
    const QString reason = info.exitCode == ERROR_PROCESS_ABORTED
        ? tr("it crashed.")
        : tr("it exited with code %1.").arg(info.exitCode);
    return tr("%1 Details: Event Viewer > Windows Logs > Application").arg(reason);
}

QString Texts::waiting()
{
    return tr("Waiting for authorization…");
}

QString Texts::notAuthorized()
{
    return tr("Not changed: the authorization was cancelled or refused.");
}

QString Texts::serviceNotAuthorized()
{
    return tr("The service wasn't changed: the authorization was cancelled or refused.");
}

QString Texts::cancelFailed(bool restart)
{
    return restart ? tr("The restart couldn't be cancelled. If the computer isn't restarting yet, stop the service: run "
                        "“sc stop ha-computer-linkd” in a terminal as an administrator.")
                   : tr("The shutdown couldn't be cancelled. If the computer isn't shutting down yet, stop the service: "
                        "run “sc stop ha-computer-linkd” in a terminal as an administrator.");
}

QString Texts::keyUsedTwice()
{
    return tr("Another computer or system uses the same place in Home Assistant. If this computer has several systems "
              "and two of them run at the same time, add one of them to Home Assistant as a computer of its own. If a "
              "disk was cloned, give one of the computers a new MachineGuid in the registry, restart it and pair it.");
}

QString Texts::untrustedCertificate()
{
    return tr("This computer doesn't trust the certificate of Home Assistant. Add the authority that issued it to the "
              "trusted root authorities of the local computer, not of the user, then disable and enable the service.");
}
