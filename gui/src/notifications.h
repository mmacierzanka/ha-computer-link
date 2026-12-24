#pragma once

#include <QHash>
#include <QJsonObject>
#include <QObject>

class AgentClient;
class DesktopNotification;

// Shows the notifications from Home Assistant and reports the clicks on their buttons.
class Notifications : public QObject
{
    Q_OBJECT

public:
    explicit Notifications(AgentClient *client, QObject *parent = nullptr);

private:
    void show(const QJsonObject &notification);
    void clear(const QString &id);
    void answer(const QJsonObject &notification, const QString &action);

    AgentClient *const m_client;
    // By the `id` from Home Assistant. Null while the service has not yet confirmed an answer.
    QHash<QString, DesktopNotification *> m_shown;
};
