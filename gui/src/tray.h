#pragma once

#include "desktopnotification.h"
#include "linux/desktop.h"

#include <QDateTime>
#include <QMenu>
#include <QPointer>
#include <QSystemTrayIcon>
#include <QTimer>

class AgentClient;
class KStatusNotifierItem;
class QMessageBox;
class ServiceControl;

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
    // The page of this computer in Home Assistant. Empty when it isn't known or isn't a web page.
    QUrl page() const;
    void openPage();
    void update();
    void updateRelevance();
    void updateNotification(const QDateTime &now);
    void notify(const QDateTime &at, qint64 seconds, bool restart);
    void updateNotice(const QString &text);
    void cancelShutdown();
    // Asks first, unless the service is off as well.
    void quit();
    void updateQuestion();
    void disableServiceAndQuit();

    AgentClient *const m_client;
    ServiceControl *const m_service;
    QMenu m_menu;
    QAction *m_cancel;
    QAction *m_openPage;
    QSystemTrayIcon m_icon{this}; // not shown in Plasma
    // Plasma hides an icon only if it says that it isn't relevant now, which QSystemTrayIcon can't. Null elsewhere,
    // because other panels may hide such an icon completely, with its menu.
    KStatusNotifierItem *m_plasmaIcon = nullptr;
    QTimer m_grace{this}; // runs while a problem may still turn out to be only a short interruption
    QPointer<DesktopNotification> m_notification;
    QPointer<DesktopNotification> m_cancelFailed;
    const bool m_inPlasma = isDesktop(QLatin1StringView("KDE"));
    // Where an update would disturb, the notification gets a text without a countdown.
    const bool m_notificationCountsDown = DesktopNotification::updatesQuietly();
    QDateTime m_notifiedAt;
    bool m_notifiedRestart = false;
    int m_countdown = 0; // tells the current one from earlier ones, even with the same time
    qint64 m_total = 0; // seconds that were left when the countdown was first seen
    QTimer m_clock; // runs only during a countdown
    QPointer<QMessageBox> m_question;
    bool m_disabling = false;
};
