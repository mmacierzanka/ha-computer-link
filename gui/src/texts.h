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
    static ServiceView service(const ServiceInfo &info, bool connected);
    static QString failure(const ServiceInfo &info);
    // For `home_assistant` of the status, without the error.
    static QString connection(const QJsonObject &homeAssistant);
    static bool isUnencrypted(const QString &url);
    static QString unencrypted();
    static QString unlockWarning(bool unencrypted);
    // Rich text without any values from the daemon.
    static QString wakeOnLan(const QJsonObject &status);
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
    // Plain text for the body of a notification. `markup` tells whether the notification server knows markup.
    static QString escapedBody(const QString &text, bool markup);
    // Plain text for a button of a notification. `mnemonics` tells whether the server turns “&” into a shortcut.
    static QString escapedLabel(QString label, bool mnemonics);
    // The title of a notification that is sent or changed right away, never the same twice in a row.
    static QString distinctTitle(const QString &title);
    static QString pairingNeeded();
    static QString waiting();
    static QString notAuthorized();
    static QString serviceNotAuthorized();
    static QString cancelFailed(bool restart);
};
