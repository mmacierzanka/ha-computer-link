#pragma once

#include "servicecontrol.h"

#include <QCoreApplication>
#include <QDateTime>
#include <QJsonObject>

enum class ServiceAction { None, Enable, Disable, Restart };

struct ServiceView {
    QString text;
    ServiceAction action = ServiceAction::None;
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
    static QString countdown(const QDateTime &at, const QDateTime &now, bool restart);
    static QString shutdownNotice(const QDateTime &at, bool restart);
    // Seconds up to the longest delay in the settings, minutes above.
    static QString shutdownNotice(const QDateTime &at, qint64 seconds, bool restart);
    // Up to three characters for the tray icon.
    static QString shortCountdown(qint64 seconds);
    // For the `code` of an API error, `message` is used for codes unknown here.
    static QString error(const QString &code, const QString &message);
    // For a failed API request: its status and body.
    static QString requestError(int status, const QJsonObject &body);
    static QString pairingNeeded();

    // These name the tools of the platform and its way to ask for an administrator, so each platform has its own.
    static ServiceView service(const ServiceInfo &info, bool connected);
    static QString waiting();
    static QString notAuthorized();
    static QString serviceNotAuthorized();
    static QString cancelFailed(bool restart);

private:
    static QString failure(const ServiceInfo &info);
    static QString keyUsedTwice();
    static QString untrustedCertificate();
};
