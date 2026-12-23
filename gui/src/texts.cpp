#include "texts.h"

#include <QLocale>
#include <QRegularExpression>

using namespace Qt::StringLiterals;

namespace
{
constexpr auto WakeOnLanUrl = "https://github.com/mmacierzanka/ha-computer-link/blob/main/docs/install.md#wake-on-lan";
}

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

QString Texts::connection(const QJsonObject &homeAssistant)
{
    if (!homeAssistant[u"url"].isString())
        return tr("Not paired");
    if (homeAssistant[u"state"].toString() != u"connected")
        return homeAssistant[u"error"].isObject() ? tr("Not connected. Trying again…") : tr("Connecting…");
    const QDateTime since = QDateTime::fromString(homeAssistant[u"since"].toString(), Qt::ISODate).toLocalTime();
    return tr("Connected since %1").arg(QLocale().toString(since, QLocale::ShortFormat));
}

bool Texts::isUnencrypted(const QString &url)
{
    return url.trimmed().startsWith(u"http://", Qt::CaseInsensitive);
}

QString Texts::unencrypted()
{
    return tr("Warning: an address with http:// isn't encrypted. Others on the network could take over the connection "
              "and shut down or restart this computer. Use https:// if you can.");
}

QString Texts::unlockWarning(bool unencrypted)
{
    const QString warning =
        tr("Warning: anyone who controls Home Assistant can then get into your session without the password.");
    if (!unencrypted)
        return warning;
    return warning + u'\n'
           + tr("This doesn't work with an http:// address, because others on the network could use it too. To turn it "
                "on, pair this computer with an https:// address.");
}

QString Texts::wakeOnLan(const QJsonObject &status)
{
    const QJsonObject network = status[u"network"].toObject();
    if (network.isEmpty())
        return tr("Unknown, there is no network connection.");
    const QString state = network[u"wake_on_lan"].toString();
    QString text;
    if (state == u"enabled")
        text = tr("Enabled in the network card");
    else if (state == u"disabled")
        text = tr("Warning: disabled. Home Assistant can't turn this computer on. <a href=\"%1\">How to enable it</a>")
                   .arg(QString::fromLatin1(WakeOnLanUrl));
    else
        text = tr("Unknown, the network card doesn't report it.");
    if (network[u"type"].toString() == u"wifi")
        text += u"<br>"_s + tr("This is a Wi-Fi connection. Waking up usually needs a cable.");
    return text;
}

QString Texts::shutdownTime(const QDateTime &at)
{
    const QDateTime local = at.toLocalTime();
    // The countdown can be as short as 5 seconds, so show them. Only the long format has them, with a time zone.
    static const QRegularExpression timeZone(uR"([\s,]*[(\[]?\bt+\b[)\]]?)"_s);
    const QString format = QLocale().timeFormat(QLocale::LongFormat).remove(timeZone).trimmed();
    const QString time = QLocale().toString(local.time(), format);
    if (local.date() == QDate::currentDate())
        return time;
    return tr("%1, %2").arg(QLocale().toString(local.date(), QLocale::ShortFormat), time);
}

QString Texts::countdown(const QDateTime &at, const QDateTime &now, bool restart)
{
    const QString text = restart ? tr("Restarting. At %1, in %2") : tr("Shutting down. At %1, in %2");
    const qint64 seconds = qMax(0, now.secsTo(at));
    QString left;
    if (seconds < 60)
        left = tr("%1 s").arg(seconds);
    else if (seconds < 60 * 60)
        left = tr("%1 min %2 s").arg(seconds / 60).arg(seconds % 60);
    else
        left = tr("%1 h %2 min").arg(seconds / (60 * 60)).arg(seconds / 60 % 60);
    return text.arg(shutdownTime(at), left);
}

QString Texts::shutdownNotice(const QDateTime &at, bool restart)
{
    return (restart ? tr("Restart at %1") : tr("Shutdown at %1")).arg(shutdownTime(at));
}

QString Texts::shutdownNotice(const QDateTime &at, qint64 seconds, bool restart)
{
    const QString left = seconds <= 600 ? tr("%1 s").arg(seconds) : tr("%1 min").arg(qRound64(seconds / 60.0));
    return (restart ? tr("Restart at %1, in %2") : tr("Shutdown at %1, in %2")).arg(shutdownTime(at), left);
}

QString Texts::shortCountdown(qint64 seconds)
{
    if (seconds < 100)
        return QString::number(seconds);
    // Rounded, because "1m" followed by "99" would look like more time.
    const qint64 minutes = qRound64(seconds / 60.0);
    return minutes < 100 ? tr("%1m").arg(minutes) : tr("%1h").arg(qRound64(minutes / 60.0));
}

QString Texts::error(const QString &code, const QString &message)
{
    if (code == u"invalid_delay")
        return tr("The delay must be between 5 and 600 seconds.");
    if (code == u"not_connected")
        return tr("There is no connection to Home Assistant. Try again when it is back.");
    if (code == u"unknown_notification")
        return tr("This notification can't be answered any more. It was already answered or removed, or the service has "
                  "been restarted.");
    if (code == u"invalid_url")
        return tr("This address isn't valid. It starts with http:// or https:// and has no user name, “?” or “#”, for "
                  "example https://ha.example.com.");
    if (code == u"invalid_code")
        return tr("This code is wrong, already used or expired. Check its 8 digits or get a new one in Home "
                  "Assistant.");
    if (code == u"already_paired")
        return tr("This code is for another computer in Home Assistant, and this one is already there too. Get a code "
                  "with Add integration or by reconfiguring this computer.");
    if (code == u"invalid_request")
        return tr("The request wasn't understood. Update HA Computer Link on this computer and in Home Assistant.");
    if (code == u"invalid_key")
        return tr("Home Assistant doesn't recognize this computer. It was removed there or paired again. Pair it once "
                  "more.");
    if (code == u"not_ready")
        return tr("Home Assistant is still starting or finishing the pairing. If this doesn't go away, check that this "
                  "computer isn't disabled there.");
    if (code == u"agent_outdated")
        return tr("This program is too old for Home Assistant. Update HA Computer Link on this computer.");
    if (code == u"integration_outdated")
        return tr("The integration in Home Assistant is too old for this program. Update HA Computer Link there.");
    if (code == u"websocket_blocked")
        return tr("A proxy in front of Home Assistant blocks the connection. Turn on WebSocket support in the proxy.");
    if (code == u"replaced")
        return tr("Another computer uses the same key, usually because its disk was cloned. Give one of them a new "
                  "/etc/machine-id, restart that computer and pair it.");
    if (code == u"protocol_error")
        return tr("Home Assistant and this computer didn't understand each other. If this doesn't go away, update HA "
                  "Computer Link on both sides.");
    if (code == u"connection_lost")
        return tr("The connection was interrupted. If this doesn't go away, check the network and Home Assistant.");
    if (code == u"cannot_resolve")
        return tr("There is no server with this name. Check the address and the network connection.");
    if (code == u"cannot_connect")
        return tr("Home Assistant doesn't answer at this address. Check that it is running and that the address and the "
                  "port are right.");
    if (code == u"certificate_untrusted")
        return tr("This computer doesn't trust the certificate of Home Assistant. Add the authority that issued it to "
                  "the trusted ones in the system, then disable and enable the service.");
    if (code == u"certificate_expired")
        return tr("The certificate of Home Assistant has expired or isn't valid yet. Renew it, or correct the clock of "
                  "this computer.");
    if (code == u"certificate_name")
        return tr("The certificate of Home Assistant is for another name. Pair with the address that the certificate "
                  "was issued for.");
    if (code == u"not_https")
        return tr("The server doesn't answer over HTTPS. Check the port, and whether the address of Home Assistant "
                  "starts with https:// in a browser.");
    if (code == u"redirected")
        return tr("This address leads to another one. Pair with the final address, often the same one with https://.");
    if (code == u"integration_not_found")
        return tr("There is no HA Computer Link integration at this address. Check the address and that the integration "
                  "is installed and this computer is enabled in it. If Home Assistant is starting, wait a moment.");
    if (code == u"address_blocked")
        return tr("Home Assistant or a proxy blocks this computer. Check the file ip_bans.yaml in Home Assistant and "
                  "the settings of the proxy.");
    if (code == u"unexpected_response")
        return tr("What answers at this address isn't Home Assistant. Check the address and the port.");
    if (message.isEmpty())
        return tr("Unexpected error.");
    // The text may come from the server. Labels wrap only between words, so a long one gets invisible places to wrap.
    static const QRegularExpression longWord(u"(\\S{30})"_s);
    return tr("The service reported an error: %1").arg(QString(message).replace(longWord, u"\\1\u200b"_s));
}

QString Texts::requestError(int status, const QJsonObject &body)
{
    if (status == 0)
        return tr("The service didn't respond.");
    if (status == 403)
        return notAuthorized();
    const QJsonValue problem = body[u"error"];
    return error(problem[u"code"].toString(), problem[u"message"].toString());
}

QString Texts::escapedBody(const QString &text, bool markup)
{
    const QString escaped = text.toHtmlEscaped();
    // KNotification turns HTML into plain text for a server without markup. The style keeps the line breaks.
    return markup ? escaped : u"<div style=\"white-space: pre-wrap\">%1</div>"_s.arg(escaped);
}

QString Texts::escapedLabel(QString label, bool mnemonics)
{
    // Servers don't agree on the meaning of a label. Plasma shows it as HTML when it looks like it, even with pictures
    // from the network, and takes “&” for a shortcut, but only before a letter. An invisible character (word joiner)
    // after both prevents that and doesn't harm elsewhere.
    label.replace(u'&', u"&\u2060"_s).replace(u'<', u"<\u2060"_s);
    return mnemonics ? label.replace(u'&', u"&&"_s) : label;
}

QString Texts::distinctTitle(const QString &title)
{
    // Within a second, Plasma refuses a notification or an update that is the same as the last one, also when that one
    // is already closed. KNotification doesn't tell, and after an update it may be unable to change or close it. A
    // varying number of invisible characters (word joiners) prevents that. Three variants, because KNotification merges
    // quick changes, so a text may be sent again after two of them.
    static int variant = 0;
    variant = (variant + 1) % 3;
    return title + QString(variant, u'\u2060');
}

QString Texts::pairingNeeded()
{
    return tr("Next step: pair this computer with Home Assistant.");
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
