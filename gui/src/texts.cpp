#include "texts.h"

#include <QLocale>
#include <QRegularExpression>

using namespace Qt::StringLiterals;

namespace
{
constexpr auto WakeOnLanUrl = "https://github.com/mmacierzanka/ha-computer-link/blob/main/docs/install.md#wake-on-lan";
constexpr auto TlsDirectory = "/etc/ha-computer-link/tls/";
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

QString Texts::lastContact(const QJsonObject &status, const QDateTime &now)
{
    const QDateTime last = QDateTime::fromString(status[u"last_contact"].toString(), Qt::ISODate);
    if (!last.isValid())
        return tr("Never since the service started. If Home Assistant is already set up, check the firewall of this "
                  "computer and the token.");
    const qint64 seconds = qMax(0, last.secsTo(now));
    if (seconds < 60)
        return tr("%1 s ago").arg(seconds);
    if (seconds < 60 * 60)
        return tr("%1 min ago").arg(seconds / 60);
    if (seconds < 24 * 60 * 60)
        return tr("%1 h ago").arg(seconds / (60 * 60));
    return QLocale().toString(last.toLocalTime(), QLocale::ShortFormat);
}

QString Texts::networkPort(const QJsonObject &status)
{
    const QJsonObject listener = status[u"listener"].toObject();
    const int port = listener[u"port"].toInt();
    const QJsonObject problem = listener[u"error"].toObject();
    if (!problem.isEmpty())
        return tr("%1 is closed. %2")
            .arg(port)
            .arg(error(problem[u"code"].toString(), problem[u"message"].toString()));
    return listener[u"https"].toBool() ? tr("%1, HTTPS").arg(port) : tr("%1, HTTP").arg(port);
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

QString Texts::token(const QJsonObject &status)
{
    const QJsonObject token = status[u"token"].toObject();
    if (!token[u"configured"].toBool())
        return tr("Not created yet. Home Assistant needs one to connect.");
    const QDateTime created = QDateTime::fromString(token[u"created_at"].toString(), Qt::ISODate).toLocalTime();
    return tr("Created on %1").arg(QLocale().toString(created, QLocale::ShortFormat));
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

QString Texts::countdown(const QDateTime &at, const QDateTime &now)
{
    const qint64 seconds = qMax(0, now.secsTo(at));
    if (seconds < 60)
        return tr("At %1, in %2 s").arg(shutdownTime(at)).arg(seconds);
    if (seconds < 60 * 60)
        return tr("At %1, in %2 min %3 s").arg(shutdownTime(at)).arg(seconds / 60).arg(seconds % 60);
    return tr("At %1, in %2 h %3 min").arg(shutdownTime(at)).arg(seconds / (60 * 60)).arg(seconds / 60 % 60);
}

QString Texts::shutdownNotice(const QDateTime &at, qint64 seconds)
{
    if (seconds <= 600)
        return tr("Shutdown at %1, in %2 s").arg(shutdownTime(at)).arg(seconds);
    return tr("Shutdown at %1, in %2 min").arg(shutdownTime(at)).arg(qRound64(seconds / 60.0));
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
    const QString readable = tr("The ha-computer-link account must be able to read it. Recommended directory: %1")
                                 .arg(QString::fromLatin1(TlsDirectory));
    if (code == u"invalid_delay")
        return tr("The delay must be between 5 and 600 seconds.");
    if (code == u"certificate_missing")
        return tr("HTTPS needs both a certificate and a key file, each with its full path.");
    if (code == u"certificate_unreadable")
        return tr("The service can't read the certificate file. %1").arg(readable);
    if (code == u"key_unreadable")
        return tr("The service can't read the key file. %1").arg(readable);
    if (code == u"certificate_invalid")
        return tr("The certificate or the key is not a valid PEM file.");
    if (code == u"key_mismatch")
        return tr("The key doesn't belong to this certificate.");
    if (code == u"certificate_expired")
        return tr("The certificate has expired or is not valid yet.");
    if (code == u"listen_failed")
        return tr("The service can't open it, another program may be using it.");
    return message.isEmpty() ? tr("Unexpected error.") : tr("The service reported an error: %1").arg(message);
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

QString Texts::notAuthorized()
{
    return tr("Not changed: the authorization was cancelled or refused.");
}

QString Texts::serviceNotAuthorized()
{
    return tr("The service wasn't changed: the authorization was cancelled or refused.");
}

QString Texts::cancelFailed()
{
    return tr("The shutdown couldn't be cancelled. To cancel it, run “shutdown -c” in a terminal.");
}
