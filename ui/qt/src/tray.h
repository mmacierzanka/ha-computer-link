#pragma once

#include "desktopnotification.h"

#include <QDateTime>
#include <QJsonObject>
#include <QList>
#include <QMenu>
#include <QPointer>
#include <QTimer>
#include <QUrl>

#include <memory>

class AgentClient;
class QMessageBox;
class ServiceControl;
class TrayIcon;

// Tray icon with its menu, the notification about a pending shutdown or restart and the question before quitting.
class Tray : public QObject
{
    Q_OBJECT

public:
    Tray(AgentClient *client, ServiceControl *service, QObject *parent = nullptr);
    ~Tray() override;

Q_SIGNALS:
    void settingsRequested();

private:
    // The address of Home Assistant. Empty when it isn't known or isn't a web page.
    QUrl page() const;
    void openPage();
    void update();
    void updateRelevance();
    void updateNotification(const QDateTime &now);
    void notify(const QDateTime &at, qint64 seconds, bool restart, const QString &system);
    // Tells about a restart into another system that has just failed.
    void updateRestartError();
    void updateNotice(const QString &text);
    void refreshSwitchMenu();
    void refreshSystems();
    void updateSwitchMenu();
    void restartInto(const QString &agentId, const QString &name);
    void cancelShutdown();
    // Asks first, unless the service is off as well.
    void quit();
    void updateQuestion();
    void disableServiceAndQuit();

    struct SwitchTarget {
        QString agentId;
        QString name;
        bool current; // the running system

        bool operator==(const SwitchTarget &) const = default;
    };

    AgentClient *const m_client;
    ServiceControl *const m_service;
    QMenu m_menu;
    QAction *m_cancel;
    QMenu *m_switchMenu;
    QAction *m_openPage;
    std::unique_ptr<TrayIcon> m_icon;
    QTimer m_grace{this}; // runs while a problem may still turn out to be only a short interruption
    QPointer<DesktopNotification> m_notification;
    QPointer<DesktopNotification> m_cancelFailed;
    QPointer<DesktopNotification> m_restartFailed;
    bool m_restartErrorNews = false; // the service has been connected without an error, so the next one is new
    bool m_wasConnected = false;
    QString m_homeAssistantState;
    QJsonObject m_systemsAnswer;
    QJsonObject m_bootEntries;
    int m_settingsGeneration = 0;
    int m_systemsGeneration = 0;
    QString m_shownOs;
    QList<SwitchTarget> m_shownTargets;
    // Where an update would disturb, the notification gets a text without a countdown.
    const bool m_notificationCountsDown = DesktopNotification::updatesQuietly();
    QDateTime m_notifiedAt;
    bool m_notifiedRestart = false;
    QString m_notifiedSystem;
    int m_countdown = 0; // tells the current one from earlier ones, even with the same time
    qint64 m_total = 0; // seconds that were left when the countdown was first seen
    QTimer m_clock; // runs only during a countdown
    QPointer<QMessageBox> m_question;
    bool m_disabling = false;
};
