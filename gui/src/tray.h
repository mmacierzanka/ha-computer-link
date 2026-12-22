#pragma once

#include <QDateTime>
#include <QMenu>
#include <QPointer>
#include <QSystemTrayIcon>
#include <QTimer>

class AgentClient;
class KNotification;
class QMessageBox;
class ServiceControl;

// Tray icon with its menu, the notification about a pending shutdown and the question before quitting.
class Tray : public QObject
{
    Q_OBJECT

public:
    Tray(AgentClient *client, ServiceControl *service, QObject *parent = nullptr);
    ~Tray() override;

Q_SIGNALS:
    void settingsRequested();

private:
    void update();
    void updateNotification();
    void notify(const QDateTime &at, qint64 seconds);
    void cancelShutdown();
    // Asks first, unless the service is off as well.
    void quit();
    void updateQuestion();
    void disableServiceAndQuit();

    AgentClient *const m_client;
    ServiceControl *const m_service;
    QMenu m_menu;
    QAction *m_cancel;
    QSystemTrayIcon m_icon{this};
    QPointer<KNotification> m_notification;
    QPointer<KNotification> m_cancelFailed;
    QDateTime m_notifiedAt;
    qint64 m_total = 0; // seconds that were left when the countdown was first seen
    QTimer m_clock; // runs only during a countdown
    QPointer<QMessageBox> m_question;
    bool m_disabling = false;
};
