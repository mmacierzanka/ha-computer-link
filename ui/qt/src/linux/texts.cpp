#include "texts.h"

ServiceView Texts::service(const ServiceInfo &info, bool connected)
{
    if (info.loadState.isEmpty())
        return {tr("Unknown. The system didn't report the state of the service."), ServiceAction::None};
    if (info.loadState == u"not-found")
        return {tr("Not installed. Install the ha-computer-link package, this application only controls the service."),
                ServiceAction::None};
    // A service that keeps crashing waits in auto-restart most of the time.
    if (info.activeState == u"failed" || info.subState == u"auto-restart")
        return {tr("Failed: %1").arg(failure(info)), ServiceAction::Restart};
    if (info.activeState == u"inactive") {
        return {info.unitFileState == u"enabled" ? tr("Stopped") : tr("Disabled"), ServiceAction::Enable};
    }
    if (info.activeState == u"deactivating")
        return {tr("Stopping…"), ServiceAction::None};
    if (info.activeState == u"activating")
        return {tr("Starting…"), ServiceAction::Disable};
    if (info.unitFileState == u"disabled")
        return {tr("Running, but it won't start with the computer"), ServiceAction::Enable};
    return {connected ? tr("Running") : tr("Running, but it doesn't respond. Trying to connect…"),
            ServiceAction::Disable};
}

QString Texts::failure(const ServiceInfo &info)
{
    QString reason;
    if (info.result == u"exit-code")
        reason = tr("it exited with code %1.").arg(info.exitStatus);
    else if (info.result == u"signal" || info.result == u"core-dump")
        reason = tr("it crashed.");
    else if (info.result == u"timeout" || info.result == u"watchdog")
        reason = tr("it didn't respond in time.");
    else if (info.result == u"start-limit-hit")
        reason = tr("it kept crashing right after the start.");
    else
        reason = tr("%1.").arg(info.result);
    return tr("%1 Details: journalctl -u ha-computer-linkd").arg(reason);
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
    return restart ? tr("The restart couldn't be cancelled. To cancel it, run “shutdown -c” in a terminal.")
                   : tr("The shutdown couldn't be cancelled. To cancel it, run “shutdown -c” in a terminal.");
}

QString Texts::keyUsedTwice()
{
    return tr("Another computer uses the same key, usually because its disk was cloned. Give one of them a new "
              "/etc/machine-id, restart that computer and pair it.");
}

QString Texts::untrustedCertificate()
{
    return tr("This computer doesn't trust the certificate of Home Assistant. Add the authority that issued it to "
              "the trusted ones in the system, then disable and enable the service.");
}
