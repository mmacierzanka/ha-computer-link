#include "texts.h"

#include <QLocale>
#include <QRegularExpression>

using namespace Qt::StringLiterals;

namespace
{
constexpr auto WakeOnLanUrl = "https://github.com/mmacierzanka/ha-computer-link/blob/main/docs/install.md#wake-on-lan";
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
              "and shut down or restart this computer, also into another system if a boot entry is chosen for it. Use "
              "https:// if you can.");
}

QString Texts::unlockWarning(bool unencrypted)
{
    const QString warning =
        tr("Warning: anyone who controls Home Assistant can then get into your session without the password. Pairing "
           "with another address or disconnecting turns this off.");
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
    if (const QString note = wifiNote(network); !note.isEmpty())
        text += u"<br>"_s + note;
    return text;
}

QString Texts::wifiNote(const QJsonObject &network)
{
    if (network[u"type"].toString() != u"wifi")
        return {};
    return tr("This is a Wi-Fi connection. Waking up usually needs a cable.");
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

QString Texts::countdown(const QDateTime &at, const QDateTime &now, bool restart, const QString &system)
{
    const qint64 seconds = qMax(0, now.secsTo(at));
    QString left;
    if (seconds < 60)
        left = tr("%1 s").arg(seconds);
    else if (seconds < 60 * 60)
        left = tr("%1 min %2 s").arg(seconds / 60).arg(seconds % 60);
    else
        left = tr("%1 h %2 min").arg(seconds / (60 * 60)).arg(seconds / 60 % 60);
    if (!system.isEmpty())
        return tr("Restarting into %1. At %2, in %3").arg(system, shutdownTime(at), left);
    return (restart ? tr("Restarting. At %1, in %2") : tr("Shutting down. At %1, in %2")).arg(shutdownTime(at), left);
}

QString Texts::shutdownNotice(const QDateTime &at, bool restart, const QString &system)
{
    if (!system.isEmpty())
        return tr("Restart into %1 at %2").arg(system, shutdownTime(at));
    return (restart ? tr("Restart at %1") : tr("Shutdown at %1")).arg(shutdownTime(at));
}

QString Texts::shutdownNotice(const QDateTime &at, qint64 seconds, bool restart, const QString &system)
{
    const QString left = seconds <= 600 ? tr("%1 s").arg(seconds) : tr("%1 min").arg(qRound64(seconds / 60.0));
    if (!system.isEmpty())
        return tr("Restart into %1 at %2, in %3").arg(system, shutdownTime(at), left);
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
        return tr("The countdown must be between 5 and 600 seconds.");
    if (code == u"invalid_boot_entry")
        return tr("This system or boot entry no longer exists. Choose again.");
    if (code == u"not_connected")
        return tr("There is no connection to Home Assistant. It can be tried again when the connection is back.");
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
        return tr("This computer is already in Home Assistant. To pair it again, get a code there with Reconfigure > "
                  "Pair again or replace a system. To use this code instead, first remove this computer there.");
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
        return keyUsedTwice();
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
        return untrustedCertificate();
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
    if (code == u"helper_failed") // not from the service, but from the GUI on Windows
        return tr("The program that passes the request to the service as an administrator didn't start or didn't answer. "
                  "Try again. If this doesn't go away, install HA Computer Link again.");
    if (message.isEmpty())
        return tr("Unexpected error.");
    return tr("The service reported an error: %1").arg(breakable(message)); // it may come from the server
}

QString Texts::connectionError(const QJsonObject &error)
{
    const QString code = error[u"code"].toString();
    if (code != u"replaced" || !error.contains(u"system"))
        return Texts::error(code, error[u"message"].toString());
    const QString system = error[u"system"].toString();
    const QString text = system.isEmpty()
        ? tr("Another system of this computer is running at the same time, e.g. in a virtual machine.")
        : tr("Another system of this computer is running at the same time: %1 (e.g. in a virtual machine).")
              .arg(breakable(system));
    return text + u' '
           + tr("They push each other out. Give one of them an entry of its own in Home Assistant: remove it with "
                "Reconfigure > Remove a system, then pair it with Add integration.");
}

QString Texts::restartError(const QJsonObject &error)
{
    const QString code = error[u"code"].toString();
    if (code == u"no_boot_entry")
        return tr("No boot entry is chosen for this system, or the chosen one no longer exists. A boot entry can be "
                  "chosen in the settings, on the Other systems tab.");
    if (code == u"boot_next_failed")
        return tr("The firmware didn't accept the boot entry. If trying again doesn't help, the system can be chosen "
                  "in the boot menu of the mainboard after a manual restart.");
    if (code == u"blocked")
        return tr("Another program is blocking the restart, e.g. a system update. Restarting will be possible once it "
                  "has finished.");
    if (code == u"internal")
        return tr("The restart failed, e.g. because the computer was asleep at the end of the countdown. If this "
                  "happens again, the log of the service tells why.");
    return Texts::error(code, error[u"message"].toString());
}

QString Texts::restartNotAuthorized()
{
    return tr("No permission to restart this computer, e.g. because another user is logged in.");
}

QString Texts::cancelError(int status)
{
    if (status != 403)
        return cancelFailed();
    return tr("No permission to cancel the countdown. Only the user whose session is on the screen or an administrator "
              "can cancel it.");
}

QString Texts::breakable(const QString &text)
{
    static const QRegularExpression longWord(u"(\\S{30})"_s);
    return QString(text).replace(longWord, u"\\1\u200b"_s);
}

QString Texts::shortName(const QString &name)
{
    constexpr qsizetype Length = 40;
    QString text = name;
    if (text.size() > Length)
        text = text.first(text[Length - 2].isHighSurrogate() ? Length - 2 : Length - 1) + u'…';
    // Some panels and Qt show HTML when it looks like it. An invisible character (word joiner) prevents that.
    return text.replace(u'<', u"<\u2060"_s);
}

QString Texts::requestError(int status, const QJsonObject &body)
{
    if (status == 0 && body.isEmpty())
        return tr("The service didn't respond.");
    if (status == 403)
        return notAuthorized();
    const QJsonValue problem = body[u"error"];
    return error(problem[u"code"].toString(), problem[u"message"].toString());
}

QString Texts::pairingNeeded()
{
    return tr("Next step: pair this computer with Home Assistant.");
}
