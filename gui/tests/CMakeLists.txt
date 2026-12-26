find_package(Qt6 REQUIRED COMPONENTS Test)

qt_add_executable(test_shared test_shared.cpp fakedaemon.h testhelpers.h)
target_link_libraries(test_shared PRIVATE core Qt6::Test)
add_test(NAME shared COMMAND test_shared)

if(WIN32)
    # Its name and place are those that the program expects of the real one.
    add_executable(fake_helper fake_helper.cpp)
    set_target_properties(fake_helper PROPERTIES OUTPUT_NAME ha-computer-linkd)
    qt_add_executable(test_windows test_windows.cpp fakedaemon.h testhelpers.h)
    target_link_libraries(test_windows PRIVATE core Qt6::Test version)
    target_compile_definitions(test_windows PRIVATE TRAY_BINARY="$<TARGET_FILE:ha-computer-link-tray>")
    add_dependencies(test_windows fake_helper ha-computer-link-tray)
    add_test(NAME windows COMMAND test_windows)
    return()
endif()

# Covers the sources of both systems. On Windows lupdate would need Qt Declarative.
add_test(NAME translations COMMAND ${CMAKE_COMMAND}
    -DLUPDATE=$<TARGET_FILE:Qt6::lupdate>
    -DSOURCE_DIR=${PROJECT_SOURCE_DIR}/src
    -DTS_FILE=${PROJECT_SOURCE_DIR}/translations/ha-computer-link_pl.ts
    -P ${CMAKE_CURRENT_SOURCE_DIR}/check_translations.cmake
)

find_program(DBUS_DAEMON dbus-daemon)
if(NOT DBUS_DAEMON)
    message(WARNING "dbus-daemon not found, the tests are skipped")
    return()
endif()

# KNotifications shows only events that it finds in the data directories.
configure_file(../data/ha-computer-link.notifyrc ${CMAKE_CURRENT_BINARY_DIR}/share/knotifications6/ha-computer-link.notifyrc COPYONLY)

# A minimal icon theme with the tray icons.
file(WRITE ${CMAKE_CURRENT_BINARY_DIR}/share/icons/hicolor/index.theme
    "[Icon Theme]\nName=Test\nDirectories=symbolic/apps\n\n[symbolic/apps]\nSize=16\nType=Scalable\n")
file(COPY ../data/ DESTINATION ${CMAKE_CURRENT_BINARY_DIR}/share/icons/hicolor/symbolic/apps
    FILES_MATCHING PATTERN "*-symbolic.svg")

qt_add_executable(test_gui test_gui.cpp fakedaemon.h fakes.h testhelpers.h)
target_link_libraries(test_gui PRIVATE core Qt6::Test)
target_compile_definitions(test_gui PRIVATE
    DBUS_DAEMON="${DBUS_DAEMON}"
    DATA_DIR="${CMAKE_CURRENT_BINARY_DIR}/share"
    TRAY_BINARY="$<TARGET_FILE:ha-computer-link-tray>"
)
add_dependencies(test_gui ha-computer-link-tray)
add_test(NAME gui COMMAND test_gui)
