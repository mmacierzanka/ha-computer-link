#pragma once

#include "servicecontrol.h"

#include <QCoreApplication>
#include <QDateTime>
#include <QJsonObject>

enum class ServiceAction { None, Enable, Disable, Restart };

struct ServiceView {
    QString text;
    ServiceAction action = ServiceAction::None;
    bool untilRestart = false; // enabled, but won't start with the system
};

// Turns the state of the service and the daemon into what the user reads.
class Texts
{
    Q_DECLARE_TR_FUNCTIONS(Texts)

public:
    // For `home_assistant` of the status, without the error.
    static QString connection(const QJsonObject &homeAssistant);
    static bool isUnencrypted(const QString &url);
    static QString unencrypted();
    static QString unlockWarning(bool unencrypted);
    // Rich text without any values from the daemon.
    static QString wakeOnLan(const QJsonObject &status);
    // For `network` of the status. Empty unless it is a Wi-Fi connection.
    static QString wifiNote(const QJsonObject &network);
    static QString shutdownTime(const QDateTime &at);
    // `system` is the other system that a restart goes into, empty for any other restart.
    static QString countdown(const QDateTime &at, const QDateTime &now, bool restart, const QString &system = {});
    static QString shutdownNotice(const QDateTime &at, bool restart, const QString &system = {});
    // Seconds up to the longest delay in the settings, minutes above.
    static QString shutdownNotice(const QDateTime &at, qint64 seconds, bool restart, const QString &system = {});
    // Up to three characters for the tray icon.
    static QString shortCountdown(qint64 seconds);
    // For the `code` of an API error, `message` is used for codes unknown here.
    static QString error(const QString &code, const QString &message);
    // For `error` in `home_assistant` of the status.
    static QString connectionError(const QJsonObject &error);
    // For `restart_into_error` of the status, without the name of the system.
    static QString restartError(const QJsonObject &error);
    static QString restartNotAuthorized();
    // For the HTTP status of a cancel that failed.
    static QString cancelError(int status);
    // For a failed API request: its status and body.
    static QString requestError(int status, const QJsonObject &body);
    static QString pairingNeeded();
    // Labels wrap only between words, so a long one gets invisible places to wrap.
    static QString breakable(const QString &text);
    // The name of a system for a menu, a tooltip or a title, cut and never taken for markup.
    static QString shortName(const QString &name);

    // These name the tools of the platform and its way to ask for an administrator, so each platform has its own.
    static ServiceView service(const ServiceInfo &info, bool connected);
    static QString waiting();
    static QString notAuthorized();
    static QString serviceNotAuthorized();
    static QString cancelFailed();

private:
    static QString failure(const ServiceInfo &info);
    static QString keyUsedTwice();
    static QString untrustedCertificate();
};
