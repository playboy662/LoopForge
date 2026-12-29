# 后端与 Core

## 使用边界

架构师初始化时，空后端项目按下述约定初始化必要框架并生成 `AGENTS.md`；非空项目先读已有规范、完整的代表性读写链路及相关配置，确认实际架构、事务机制和字段维护方式，再据实生成或更新项目级 `AGENTS.md`。已有文件保留有效约束并定向补充，缺少该文件不代表空项目。下述模块结构、包路径、模型命名及框架接入模板用于新项目；已有项目保留当前持久化框架、目录、契约和继承模式。差异单独说明，未获迁移授权不按模板重构。事务正确性、数据一致性和字段安全要求在实际实现中仍须满足。

## 真实基础库接入

- 先核对目标 Core 2.0 的构建声明、启动入口、响应类型、异常分支和自动配置。真实启用所需 web/startup 能力，不能只删除本地设施而不接入基础库。必要传递依赖与应用显式功能应分开说明。
- 启动调用 `ApplicationRun.run("服务名", Application.class, args)`，服务名按本项目确定，直接字符串即可；这不允许领域值任意散落。ApplicationRun 可能接管应用名、profile、日志及 Nacos 导入，须读真实实现，不能保证离线可启动或复制参考工程凭据。
- 保留 `com.chinaservices.core.mybatis.service.BaseService` 与 `BaseServiceImpl` 的适用继承和真实泛型顺序；不能误判其不存在而换成官方 IService/ServiceImpl。
- 统一启动、响应和异常复用 Core。业务失败用 `ServiceException(领域错误枚举)`，错误码保持已确认值，演示未分配码如实标注。不得将未知系统异常原文包装为可信业务消息。
- 不重建本地全局 Handler、Filter、通用 catch 包装、请求关联基础设施或应用国际化来维持旧设计。发现只读基础库无法满足的安全差异，给实际源码与最小影响证据，沿既有任务升级处理，不越权改库。

## 分层与模型

- 初始化 C12 MyBatis-Plus 后端时，以本节为模块结构和职责依据。空仓使用根 Maven 聚合 POM，下设 `<服务名>-api` 和 `<服务名>-biz`，服务名和 Java 根包取自目标项目。把实际模块名、根包和本节职责写入项目 `AGENTS.md`。已有仓库沿用其已确认的模块名和包路径。
- `*-api` 承载对外契约，业务实现与持久化归 `*-biz` 或项目对应模块。空仓的包结构如下，`<服务名>`、`<根包目录>`、`<业务>` 和 `Xxx` 根据目标项目确定。需要对应职责时创建目录和文件。

```text
<服务名>/
├── pom.xml
├── <服务名>-api/
│   ├── pom.xml
│   └── src/main/java/<根包目录>/
│       ├── common/
│       │   ├── constant/
│       │   └── enums/
│       └── data/<业务>/dto/
│           ├── XxxCreateDTO.java
│           ├── XxxUpdateDTO.java
│           ├── XxxQueryDTO.java
│           └── XxxDTO.java
└── <服务名>-biz/
    ├── pom.xml
    └── src/
        ├── main/
        │   ├── java/<根包目录>/
        │   │   ├── Application.java
        │   │   ├── common/
        │   │   │   ├── config/
        │   │   │   ├── properties/
        │   │   │   ├── constant/
        │   │   │   ├── enums/
        │   │   │   └── exception/<业务>/XxxError.java
        │   │   ├── adapter/web/<业务>/XxxController.java
        │   │   └── core/<业务>/
        │   │       ├── service/
        │   │       │   ├── XxxService.java
        │   │       │   └── impl/XxxServiceImpl.java
        │   │       ├── repository/XxxRepository.java
        │   │       ├── converter/XxxConverter.java
        │   │       ├── model/
        │   │       │   ├── bo/XxxBO.java
        │   │       │   └── vo/XxxVO.java
        │   │       ├── mapper/
        │   │       │   ├── XxxMapper.java
        │   │       │   └── XxxMapper.xml
        │   │       └── entity/XxxEntity.java
        │   └── resources/
        │       ├── application.yml
        │       └── application-local.yml
        └── test/java/<根包目录>/
```

`<根包目录>` 对应 Java 根包的目录形式。API 的对象模型统一放在 `*-api` 的 `data.<业务>.dto` 下，并以 `DTO` 结尾；新增、修改、查询及分页条件、响应数据都使用 DTO，例如 `XxxCreateDTO`、`XxxUpdateDTO`、`XxxQueryDTO`、`XxxDTO`。Core 统一响应封套与分页容器按实际能力复用。启动类位于业务模块的 Java 根包。

业务模块的模型按用途放在 `core.<业务>.model` 下。`model.bo` 放内部业务处理、编排和结构化查询条件对象，`model.vo` 放内部结果视图。BO、VO 按职责需要创建，保留中文类和字段注释；对外输入与输出由 API DTO 表达，业务内部模型通过转换接口与 DTO 衔接。API 模块保持对业务实现模块的依赖隔离。

对象转换统一使用 MapStruct。每个业务模块在自己的 `core.<业务>.converter` 下定义独立的 `XxxConverter` 转换接口，负责本模块 Entity、BO、VO 与 API DTO 之间实际需要的转换。各业务模块不共用业务转换类，也不把转换集中到 `common` 的万能 Converter 中。

转换接口使用 `@Mapper(componentModel = "spring", unmappedTargetPolicy = ReportingPolicy.ERROR)`，通过 Spring 注入调用，具体实现由 MapStruct 注解处理器生成。字段差异、ID 字符串、日期时区和空值语义使用明确的 `@Mapping` 或命名转换方法表达。转换接口承担结构映射，业务校验、查询和事务继续由对应业务层负责。POM 集中管理 MapStruct 与注解处理器版本，并配置 `mapstruct-processor` 和配合 Lombok 所需的 `lombok-mapstruct-binding`；验证编译时实际生成转换实现。

`common` 按职责组织共享代码。对外契约使用的常量、枚举归属提供方 `*-api`，服务内部的常量、枚举、Bean 装配、配置属性和业务错误归属 `*-biz`。各包按实际需要创建，共享定义维持单一来源。业务错误枚举实现 Core `BizError`，由 Core `ServiceException` 表达失败。已有 Core 统一响应和全局异常处理继续复用。

需要自定义 SQL 时，`XxxMapper.xml` 与 `XxxMapper.java` 同目录，均位于 `src/main/java/<根包目录>/core/<业务>/mapper/`。XML namespace 使用 Mapper 接口全限定名。核对父 POM 已有资源配置；需要时在业务模块 POM 的资源配置中包含 `src/main/java` 下的 `**/*.xml`，使 XML 按包路径进入 JAR，同时保留 `src/main/resources` 及已有资源过滤规则。MyBatis XML 加载范围与该包路径一致，验证调用能实际加载对应语句。

Mapper 接口的注册方式以实际依赖制品为准。Core 提供按 `com.chinaservices.core.mybatis.mapper.BaseMapper` 标记扫描的自动配置时，业务 Mapper 继承该接口、位于应用根包内且扫描已启用，即可自动注册，省去逐接口的 MyBatis `org.apache.ibatis.annotations.Mapper`。已有自定义扫描器时核对其扫描规则。Core 标记扫描启用时，普通查询接口需要显式纳入扫描，单独标注 MyBatis `@Mapper` 无法使其通过 `BaseMapper` 标记筛选。采用应用自己的 `@MapperScan` 接管扫描时，须覆盖原有实体 Mapper 与独立查询 Mapper 的注册范围。实际制品缺少 Core 扫描能力时，按项目明确采用的扫描方案完成注册。对象转换接口使用的 `org.mapstruct.Mapper` 负责生成转换实现，独立于 MyBatis 的接口注册。

- Controller 只保留接口入口、必要 HTTP 适配和调用编排；禁止内嵌实体、请求或响应数据模型。按职责定义独立 DTO，不给响应 DTO 加持久化注解；不增加无需求的构建 SHA、配置解析或防御性包装。
- 按团队实际 Repository 约定收敛查询条件判断、归一化、校验和查询编排，接收结构化条件，不把 ServletRequest/MultiValueMap 等 HTTP 载体送入数据访问层。Controller 的业务参数也必须使用下节规定的 DTO；未知/重复参数识别按既有 HTTP 绑定机制补充，不以 Map 入参实现，不平行新建 Parser/Validator/Facade。
- 面向表实体的 C12 MyBatis-Plus Service 接口继承 `BaseService<Entity>`，由 `service.impl` 中独立的 `@Service` 实现继承 `BaseServiceImpl<Mapper, Entity>`。ServiceImpl 承担业务编排和写事务。Repository 负责结构化查询和持久化访问，不实现业务 Service 接口。实体 Mapper 复用 Core `BaseMapper`，避免重复注入基类已提供的 Mapper。纯查询按下节的独立查询规则组织。迁移职责时沿调用链核对事务、规范化、查询、回读和错误语义，避免循环依赖与 API 对实现层的反向引用。
- 实体、请求和响应模型均有中文类/字段注释，准确说明业务含义、必要单位、枚举、ID、时间及空值。保留必要映射与校验，不为文档机械新增依赖。
- 空仓初始化时，可变实体的普通访问器使用 Lombok `@Getter` / `@Setter`，配置所需的依赖和注解处理。已有项目沿用其 Lombok 约定，保留带业务逻辑的访问器和既有 `equals`、`hashCode`、`toString` 语义。
- 接口源码采用真实依赖兼容的统一文档注解，说明参数、用途及 Core 响应语义，与 OpenAPI 一致；不混用 Swagger2/OpenAPI3，不以 YAML 替代源码文档。

### HTTP 接口模型与 Apifox

- 业务请求与响应字段必须有明确的静态类型。GET 查询、分页与筛选使用独立 `XxxQueryDTO`；POST/PUT/PATCH 等请求体使用对应的新增、修改 DTO；业务响应使用独立 `XxxDTO`。简单路径 ID 或单个标量参数按实际语义声明，不为凑 DTO 包装无关字段。DTO 位于 `*-api` 的 `data.<业务>.dto`，禁止内嵌在 Controller。
- 禁止以 `Map`、`MultiValueMap`、`JSONObject`、`JsonNode`、裸 `Object` 或 JSON 字符串承载业务请求/响应字段。禁令同样覆盖 DTO 的业务字段、嵌套集合、`ResponseData<Map<...>>`、`PageResult<Object>` 等泛型内容；不能用动态对象或手写文档掩盖接口类型缺失。集合明确元素 DTO，固定业务字段逐项建模。该约束针对对外业务契约，不禁止框架内部参数检查或业务内部索引使用 Map。
- Spring MVC 的 GET 查询沿目标依赖使用 `@Valid @ModelAttribute XxxQueryDTO`；实际采用 springdoc 时配合兼容的 `@ParameterObject`，确保查询字段展开为 query parameters，不能为了文档把 GET 改成请求体。JSON 请求使用 `@Valid @RequestBody XxxCreateDTO/XxxUpdateDTO`。DTO 类型、访问器/构造方式和注解必须与实际 Spring、校验器和文档组件兼容，不能仅照抄注解名称。
- DTO 类和字段保留中文说明及实际版本兼容的 `@Schema`，说明字段类型、必填、长度、范围、枚举、格式、默认值与空值语义；响应沿真实 Core `ResponseData`、分页容器并保留具体 DTO 泛型。不得用未参数化封套、`ResponseData<?>`、`ResponseData<Object>` 或 Entity 代替已知业务响应模型。
- DTO 绑定不能削弱现有严格校验。默认绑定与 `@Valid` 不会自动拒绝未知/重复 query 参数，也可能接受原契约拒绝的类型转换；按项目已有 HTTP 边界机制保留这些规则及分页、Unicode、空值和枚举行为，入口只保留必要适配。不能为了禁 Map 就静默忽略非法参数，也不能把 HTTP 请求载体传入 Service、Repository 或 Mapper。
- 修改接口后，在获准的验证环境读取实际生成的 OpenAPI：核对 GET 参数展开、请求体 schema、字段中文说明、约束和响应封套/分页内的具体 DTO；业务字段不能退化为无类型对象或 `additionalProperties` 字典。核对该文档能被 Apifox 识别，条件允许时实际导入；未运行或未实际导入必须如实说明，不能把手写 OpenAPI、注解存在或编译成功当作导入已通过。不新增固定脚本门禁或独立报告来替代这项验证。

### 多表 JOIN 与独立查询

围绕主表的多表 JOIN 查询，直接在主表 `XxxMapper` 中声明查询方法，并在同目录 `XxxMapper.xml` 中编写 SQL。主表 Mapper 继承 Core `BaseMapper<主表Entity>`，API 查询 DTO 通过本模块转换接口转为内部查询 BO，Mapper 接收该 BO，查询结果按用途返回 `model.bo` 或 `model.vo`，再转换为 API 响应 DTO。JOIN 中的重名列明确写别名，并与结果模型字段或 `resultMap` 对应。

XML 通过 `<mapper namespace="主表Mapper接口全限定名">` 绑定接口，`<select id="查询方法名">` 绑定方法，`resultType` 或 `resultMap` 对应实际查询结果。查询入参通过 `@Param("condition")` 绑定内部查询 BO，SQL 使用 `#{condition.字段}` 传值。

完全独立、没有主表 CRUD 职责的查询可声明普通 `XxxQueryMapper` 接口，在同目录 XML 中维护 JOIN SQL，按上述规则显式完成注册。查询投影作为返回类型；`BaseMapper` 的泛型保留真实表实体语义。按需定义普通查询 Service，避免为查询投影暴露通用增删改接口。`resultMap extends="已有resultMap的id"` 仅用于复用已有字段映射，有实际复用需求时使用。

## 事务与一致性

- 新项目的业务写操作在 ServiceImpl 的业务入口显式声明 `@Transactional(rollbackFor = Exception.class)`。一次业务动作涉及的主表、明细、状态及其他本库写入共享明确的事务边界；Controller 不承担事务，Repository、Mapper 不承担跨业务编排。消息消费、定时任务等写库入口同样调用受事务管理的业务服务。
- 不依赖 `save*` 等方法名前缀自动获得事务，不新增 `tx.expression` 等全局表达式事务。已有项目先核实实际事务配置、事务管理器和基础类行为，在 `AGENTS.md` 中记录，不能把未知配置当成已有保障。
- 确认调用经过 Spring 事务代理；不依赖同类自调用或私有方法上的注解生效。多数据源场景使用对应事务管理器，不假定一个本地事务覆盖所有数据源。
- 写链路异常继续抛出，使事务回滚；禁止 catch 后只记日志、返回成功或吞掉发送失败。已确认业务失败使用 Core 业务异常，未知异常保留安全兜底，不把内部原文包装为业务提示。
- 纯查询不套写事务，需要一致性读时再明确只读事务及实际隔离级别。远程调用、文件解析和长耗时处理不整体包进长事务；批量写按业务原子性拆分。确需独立事务时，显式确定传播行为、超时和独立提交的业务含义。
- 本地事务仅保证本库操作的一致性，不会回滚已经成功的 Feign、HTTP 或 MQ 副作用。涉及消息时沿目标项目的可靠消息、补偿、重试和幂等机制设计；若要求发送失败回滚本库，发送入口必须同步返回可检查的结果或抛异常，不能据此声称消息与数据库原子提交。
- 编号唯一、并发修改、重复提交及删除约束不能只靠页面校验。按实际业务使用数据库约束、条件更新或版本校验，检查受影响行数，明确冲突和重复请求语义。验证事务时覆盖中途失败回滚，不能只验证成功写入。

## 命名与方法职责

- 新项目包名小写，类和接口使用 UpperCamelCase，方法、Java 字段使用 lowerCamelCase，常量使用 UPPER_SNAKE_CASE，数据库表和列使用 lower_snake_case。同一业务概念在接口、模型和 SQL 中保持一致名称，禁止无业务含义的缩写和万能 `Utils`、`Manager` 类。
- API 对象统一以 `DTO` 结尾，内部业务对象使用 `BO`，内部结果视图使用 `VO`；Controller、Service、ServiceImpl、Repository、Mapper、Entity、Converter 按职责命名。已有项目保留其已确认命名，在 `AGENTS.md` 中写清对应关系。
- 读方法使用 `get/find/query/select/search/is/count/list/page` 等能表达行为的名称；写方法使用 `save/update/delete/process/add/create/insert/batch` 等名称。读方法不得暗含业务写操作，写方法不得伪装成查询；方法名不能代替事务声明。
- 方法形参不超过 3 个，分页对象计入数量；超出时按业务语义复用或封装明确类型的对象，API 使用 DTO、内部使用 BO，不用 `Map<String, Object>` 或混装无关字段规避。不要在下一层又拆回一串标量，也不因参数封装就添加自定义 SQL。
- 领域枚举和错误码名称表达具体业务语义，稳定 code 与中文展示分开。Feign 接口使用 `RemoteXxxService` 等明确名称，定义在被调用方 `*-api`，调用方依赖其契约，入参与返回数据使用 API DTO，不引用被调用方 Entity 或实现模块。

## 基础字段、类型与校验

### 基础实体与审计字段

新项目优先复用目标 Core 中适配当前持久化框架的基础实体和填充机制，不重复定义继承字段。先核对真实类型、主键策略、字段映射和填充器；不能将 JPA 的基础模型、主键注解或保存入口直接套到 MyBatis-Plus。已有项目按其实际基类和数据库字段生成 `AGENTS.md`，不为统一名称擅自迁移表或改类型。

新建业务表的公共字段约定如下；Java 字段类型与目标 Core 基类保持一致。

| Java 字段 | 数据库列 | 维护规则 |
| --- | --- | --- |
| `id` | `id` | 复用真实主键生成策略，Long ID 对外使用字符串，避免前端精度丢失 |
| `tenancy` | `tenancy` | 租户标识，默认 `1`；有登录上下文时由服务端确定合法范围 |
| `companyId` | `company_id` | 公司标识，按服务端上下文或已确认业务入口赋值 |
| `creator` | `creator` | 创建人，新增时由服务端维护 |
| `createTime` | `create_time` | 创建时间，新增时维护，更新不重置 |
| `modifier` | `modifier` | 修改人，新增和更新时由服务端维护 |
| `modifyTime` | `modify_time` | 修改时间，新增和更新时维护 |

- DTO 不允许客户端随意覆盖审计字段和租户、公司归属；MapStruct 更新映射明确忽略不可修改字段。跨租户、跨公司业务必须有明确入口和范围，不凭前端传值取得权限。
- 新增、更新、批量写和原生 SQL 都须保证公共字段正确；不能只假定自动填充对每条路径有效。未登录场景复用目标 Core 已确认的用户兜底标识，明确 `null`、无维度哨兵值和真实 ID 的区别，不伪造登录身份。
- 逻辑删除标记、版本字段如有需要，复用实际框架及业务约定，所有查询、JOIN 和条件更新保持一致，不能另设一套冲突语义。
- 新表和所有字段必须有中文注释，默认 `NOT NULL` 并给合理默认值：数值 `0`、字符串 `''`、布尔或 tinyint `0`、`tenancy` 为 `1`、时间为 `CURRENT_TIMESTAMP`；主键和自动生成列遵循实际生成策略。可选业务值使用明确的哨兵及边界转换，不能混淆为空和真实值。按实际查询范围补索引，唯一约束结合业务和历史数据确认。

### 字段契约与表示

- 每个请求字段明确必填、最大长度、格式、数值范围、精度和枚举集合。按语义使用 `@NotNull/@NotBlank/@NotEmpty`、`@Size`、数值范围及精度校验，入口启用实际校验机制；嵌套对象和集合项需要级联校验。依赖版本决定使用 `javax` 或 `jakarta`，不混用。
- 编号等格式字段使用对应正则或专用规则；归一化、Unicode 长度、空白和空值规则与业务契约一致。字段长度和范围在数据库、DTO、前端、OpenAPI/Apifox 中保持一致，唯一性校验覆盖并发冲突。
- DTO 使用实际 OpenAPI 版本兼容的 `@Schema` 说明字段含义、必填、长度、范围、单位、枚举和示例，相关源码保留中文类及字段注释。新增或修改字段同步更新接口文档，不能只有数据库列说明。
- 新契约的 Long 和 BigDecimal 对外默认序列化为字符串，复用 Core 已有序列化能力；精确金额、数量、重量、体积等使用 BigDecimal。金额默认两位小数、HALF_UP，数量等按业务确定精度，数据库、接口和展示一致。已有契约保留实际字段类型，不全局修改 Jackson 破坏兼容性。
- 新契约日期时间默认 `yyyy-MM-dd HH:mm:ss`，日期 `yyyy-MM-dd`，时间 `HH:mm:ss`，明确时区；时间戳明确秒或毫秒。新增业务时间优先使用合适的 `java.time` 类型，继承的历史 Date 字段保持兼容，不手拼日期字符串。
- 状态使用稳定枚举 code 并说明合法值；布尔及状态字段沿已确认的单一表示，不混用 `true/false`、`Y/N` 与 `0/1`，不以中文展示名作为业务判断值。

## 契约与数据边界

- 分别核对 HTTP 与业务 code、success/msg/data 类型和失败 data=null 等真实组合；Core 一般/业务异常可能 HTTP200，路由和方法错误又有不同组合，不能沿用本地旧封套的假设。
- 查询必须保留当前业务确认的 Unicode 空白、归一化码点长度、字面查询、精确枚举、正整数字符串/Long 溢出、分页默认及上限、未知/重复参数、SQL 排序和逻辑删除约束。具体长度、页大小、错误码由项目契约确定，不强制复刻某个库位示例。
- 请求无效与持久化脏数据回读分别处理；不将系统数据异常伪装成合法业务空态。不用内存样例或 mock 替代正式持久化验收。
- SQL DDL 保留独立约束、表/字段注释和明确空值语义，按真实查询 scope 设置索引；不得为引用 Java 常量删除数据库约束。不要擅自执行迁移、seed 或生产 SQL。

## 配置范围

- H2 数据源、初始化和测试适配限于 `local` 配置或测试资源。涉及正式库的 MyBatis 方言适配优先复用已有机制。确需新增 Bean 时，核对 Mapper 消费处、匹配路径与实际数据库方言，保持正式库语义。
- 请求特有的严格 JSON 类型约束优先在对应入参边界实现。变更全局 Jackson 配置前须确认全应用契约和受影响接口。迁移或移除配置时回归已有 HTTP 拒绝行为与 Core 错误响应。

## 中文与安全边界

应用不接 I18nMessage/I18nUtils、语言资源、语言选择状态或 Accept-Language 协商；Core 必要内部消息能力、Locale.ROOT 稳定归一化和固定日期格式器不是应用多语言功能，不能机械删除。

核验目标基础库实际版本和发布制品：直接 IAE 与直接/既有一层 Framework 的限定安全补丁只覆盖特定出口；默认消息服务中文、未装配降级和资源覆盖须分别描述，不承诺任意部署固定文案。Business/ServiceException 直接及一层 cause 的原 code/msg 透传与 Feign 技术原文来源风险仍未闭环，不声称全部 API 安全，不另造本地可信白名单。合法领域异常的已确认中文与 code 继续保持。
