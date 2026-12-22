#pragma once

#include <QDateTime>
#include <QMenu>
#include <QPointer>
#include <QSystemTrayIcon>

class AgentClient;
class KNotification;

// Tray icon with its menu, and the notification about a pending shutdown.
class Tray : public QObject
{
    Q_OBJECT

public:
    explicit Tray(AgentClient *client, QObject *parent = nullptr);
    ~Tray() override;

Q_SIGNALS:
    void settingsRequested();

private:
    void update();
    void updateNotification();
    void cancelShutdown();

    AgentClient *const m_client;
    QMenu m_menu;
    QAction *m_cancel;
    QSystemTrayIcon m_icon{this};
    QPointer<KNotification> m_notification;
    QPointer<KNotification> m_cancelFailed;
    QDateTime m_notifiedAt;
};
