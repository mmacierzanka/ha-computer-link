#pragma once

#include <QDialog>

class MessageArea;
class QLineEdit;
class QPushButton;

// Asks for the address of Home Assistant and the code. The settings window sends them to the service.
class PairingDialog : public QDialog
{
    Q_OBJECT

public:
    // `url` is the current address, empty when the computer isn't paired.
    explicit PairingDialog(const QString &url, QWidget *parent = nullptr);

    // Keeps what has been entered, so that it can be corrected.
    void showError(const QString &code, const QString &text);

Q_SIGNALS:
    void submitted(const QString &url, const QString &code);

protected:
    bool event(QEvent *event) override;

private:
    void submit();
    void setWaiting(bool waiting);
    void updateWarning();
    void updateButton();

    QLineEdit *m_url;
    QLineEdit *m_code;
    MessageArea *m_warning;
    MessageArea *m_message;
    QPushButton *m_pair;
    bool m_waiting = false;
};
