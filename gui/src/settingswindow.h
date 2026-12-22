#pragma once

#include "texts.h"

#include <QDialog>
#include <QPointer>

class AgentClient;
class QCheckBox;
class QLabel;
class QLineEdit;
class QPushButton;
class QScrollArea;
class QSpinBox;

class SettingsWindow : public QDialog
{
    Q_OBJECT

public:
    SettingsWindow(AgentClient *client, ServiceControl *service, QWidget *parent = nullptr);

    // Shows the window and brings it to the front.
    void present();

protected:
    bool event(QEvent *event) override;
    bool eventFilter(QObject *watched, QEvent *event) override;
    void showEvent(QShowEvent *event) override;

private:
    enum class MessageKind { Information, Warning };

    QWidget *createServiceSection();
    QWidget *createHomeAssistantSection();
    QWidget *createShutdownSection();
    QWidget *createWakeOnLanSection();
    QWidget *createHttpsSection();

    void updateState();
    void updateTimes();
    void updateButtons();
    void focusNextStep();
    void growToFit();

    void showMessage(MessageKind kind, const QString &text);
    void clearMessage();
    // Between these two an administrator's request is waiting for its answer.
    void startWaiting();
    void finishWaiting();

    void changeService();
    void cancelShutdown();
    void createToken();
    void showToken(const QString &token);

    void loadSettings();
    // `keepEdits` leaves the fields that the user has changed.
    void fillFields(QJsonObject settings, bool keepEdits);
    // The difference between the fields and the settings of the daemon, as a PATCH body.
    QJsonObject changes() const;
    void applyChanges();

    AgentClient *const m_client;
    ServiceControl *const m_service;
    ServiceAction m_action = ServiceAction::None;
    QJsonObject m_settings;
    bool m_wasConnected = false;
    bool m_waiting = false;
    bool m_cancelFailed = false; // and the message says so
    int m_neededHeight = 0;
    QPointer<QWidget> m_focusBefore;
    bool m_enableFocused = false;
    bool m_tokenFocused = false;
    QTimer m_clock;

    QScrollArea *m_scroll;
    QLabel *m_serviceState;
    QPushButton *m_serviceButton;
    QLabel *m_lastContact;
    QLabel *m_port;
    QLabel *m_tokenState;
    QPushButton *m_newToken;
    QLabel *m_pending;
    QPushButton *m_cancel;
    QSpinBox *m_delay;
    QLabel *m_wakeOnLan;
    QLabel *m_interface;
    QLabel *m_mac;
    QPushButton *m_copyMac;
    QCheckBox *m_https;
    QLineEdit *m_certificate;
    QPushButton *m_browseCertificate;
    QLineEdit *m_key;
    QPushButton *m_browseKey;
    QWidget *m_messageArea;
    QLabel *m_messageIcon;
    QLabel *m_message;
    QPushButton *m_apply;
    QPushButton *m_close;
};
